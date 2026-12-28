package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/img"
)

const (
	patternPrefix = "pattern:"
	mediaRetry    = 3 * time.Second // before a missing or broken file is tried again
	videoRate     = 60              // frames a second asked of the video reader; it repeats or skips to fit
)

var (
	videoTypes = []string{".mp4", ".mov", ".avi", ".mkv", ".webm", ".m4v", ".gif", ".wmv", ".mpg"}
	imageTypes = []string{".png", ".jpg", ".jpeg", ".bmp", ".tif", ".tiff", ".webp"}
)

// IsMedia is a file the lights can play.
func IsMedia(name string) bool {
	t := fileType(name)
	return slices.Contains(videoTypes, t) || slices.Contains(imageTypes, t)
}

func fileType(path string) string { return strings.ToLower(filepath.Ext(path)) }

// frameSpec is the picture asked of a media file.
type frameSpec struct {
	w, h     int
	fit      string  // crop or stretch
	panSpeed float64 // picture widths (or heights) a second
	panDir   string
}

// media is a picture that pans or a video that plays.
type media interface {
	frame(dt float64, s frameSpec) *img.Image
	close()
}

func openMedia(path string) (media, error) {
	switch t := fileType(path); {
	case slices.Contains(imageTypes, t):
		pic, err := img.Load(path)
		if err != nil {
			return nil, err
		}
		return &pan{pic: pic}, nil
	case slices.Contains(videoTypes, t):
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("can't open video %s", filepath.Base(path))
		}
		if _, err := findFFmpeg(); err != nil {
			return nil, err
		}
		return &video{path: path}, nil
	}
	return nil, fmt.Errorf("unsupported file %s", filepath.Base(path))
}

// ScanMedia lists the media folder by name.
func ScanMedia(dir string) []string {
	var out []string
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if IsMedia(f.Name()) {
			out = append(out, filepath.Join(dir, f.Name()))
		}
	}
	return out
}

// pan is a picture scaled to the canvas and scrolled round and round.
type pan struct {
	pic    *img.Image
	spec   frameSpec
	strip  *img.Image
	offset float64
	out    *img.Image
	resize img.Resizer
}

func (p *pan) close() {}

func (p *pan) frame(dt float64, s frameSpec) *img.Image {
	sideways := s.panDir == "left" || s.panDir == "right"
	if p.strip == nil || p.spec.w != s.w || p.spec.h != s.h || p.spec.panDir != s.panDir {
		if sideways {
			p.strip = img.New(max(1, int(float64(p.pic.W)*float64(s.h)/float64(p.pic.H))), s.h, 3)
		} else {
			p.strip = img.New(s.w, max(1, int(float64(p.pic.H)*float64(s.w)/float64(p.pic.W))), 3)
		}
		p.resize.Image(p.strip, p.pic, img.Area)
		p.out = img.New(s.w, s.h, 3)
	}
	p.spec = s
	step := s.panSpeed * float64(s.h) * dt
	if sideways {
		step = s.panSpeed * float64(s.w) * dt
	}
	if s.panDir == "left" || s.panDir == "up" {
		p.offset += step
	} else {
		p.offset -= step
	}
	// a strip shorter than the canvas repeats
	wrap := func(a, n int) int { return (a%n + n) % n }
	off, st := int(p.offset), p.strip
	for y := range s.h {
		if !sideways {
			from := wrap(y+off, st.H) * st.W * 3
			copy(p.out.Pix[y*s.w*3:], st.Pix[from:from+s.w*3])
			continue
		}
		row, to := st.Pix[y*st.W*3:(y+1)*st.W*3], p.out.Pix[y*s.w*3:(y+1)*s.w*3]
		for at := wrap(off, st.W) * 3; len(to) > 0; at = 0 {
			to = to[copy(to, row[at:]):]
		}
	}
	return p.out
}

// stillImage is a picture fitted inside the zone, whole and centred, black around it.
func stillImage(path string, rows, cols int) (*img.Image, error) {
	pic, err := img.Load(path)
	if err != nil {
		return nil, err
	}
	k := min(float64(cols)/float64(pic.W), float64(rows)/float64(pic.H))
	small := img.New(max(1, int(math.RoundToEven(float64(pic.W)*k))), max(1, int(math.RoundToEven(float64(pic.H)*k))), 3)
	new(img.Resizer).Image(small, pic, img.Area)
	out := img.New(cols, rows, 3)
	top, left := (rows-small.H)/2, (cols-small.W)/2
	for y := range small.H {
		copy(out.Pix[((y+top)*cols+left)*3:], small.Pix[y*small.W*3:(y+1)*small.W*3])
	}
	return out, nil
}

// FFmpegDir is one more folder that may hold ffmpeg.
var FFmpegDir string

// findFFmpeg looks next to this program first, then in FFmpegDir and the usual places.
func findFFmpeg() (string, error) {
	dirs := []string{FFmpegDir}
	if exe, err := os.Executable(); err == nil {
		dirs = []string{filepath.Dir(exe), FFmpegDir}
	}
	for _, dir := range dirs {
		for _, name := range []string{"ffmpeg.exe", "ffmpeg"} {
			if p := filepath.Join(dir, name); dir != "" && isFile(p) {
				return p, nil
			}
		}
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", errors.New("can't play videos: ffmpeg isn't installed next to this program")
	}
	return p, nil
}

func isFile(p string) bool {
	s, err := os.Stat(p)
	return err == nil && s.Mode().IsRegular()
}

// video is played by ffmpeg in its own process, on the graphics card when it can. The process hands over frames
// already shrunk to the lights' size, and a video that breaks it can't take the lights down.
type video struct {
	path   string
	spec   frameSpec
	frames chan *img.Image
	stop   context.CancelFunc
	now    *img.Image
	due    float64
	failed atomic.Bool
	wait   time.Time
}

func (v *video) close() {
	if v.stop != nil {
		v.stop()
	}
}

func (v *video) frame(dt float64, s frameSpec) *img.Image {
	if v.now == nil || v.spec.w != s.w || v.spec.h != s.h || v.spec.fit != s.fit || v.failed.Load() && time.Now().After(v.wait) {
		v.close()
		if v.now == nil || v.now.W != s.w || v.now.H != s.h {
			v.now = img.New(s.w, s.h, 3)
		}
		v.spec, v.wait = s, time.Now().Add(mediaRetry)
		v.failed.Store(false)
		v.play()
	}
	v.due = min(v.due+dt*videoRate, 8)
	for ; v.due >= 1; v.due-- {
		select {
		case f, ok := <-v.frames:
			if ok {
				v.now = f
			}
		default: // the reader is behind: hold this frame, never the lights
			return v.now
		}
	}
	return v.now
}

func (v *video) play() {
	ctx, stop := context.WithCancel(context.Background())
	v.stop, v.frames = stop, make(chan *img.Image, 6)
	size := fmt.Sprintf("%d:%d", v.spec.w, v.spec.h)
	shape := "scale=" + size + ":flags=area"
	if v.spec.fit != "stretch" {
		shape = "scale=" + size + ":force_original_aspect_ratio=increase:flags=area,crop=" + size
	}
	bin, err := findFFmpeg()
	if err != nil {
		v.failed.Store(true)
		return
	}
	cmd := exec.CommandContext(ctx, bin, "-v", "error", "-nostdin", "-hwaccel", "auto", "-stream_loop", "-1", "-i", v.path,
		"-an", "-sn", "-vf", fmt.Sprintf("fps=%d,%s", videoRate, shape), "-f", "rawvideo", "-pix_fmt", "rgb24", "-")
	hideWindow(cmd)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		v.failed.Store(true)
		return
	}
	go func(frames chan<- *img.Image, w, h int) {
		defer func() {
			stop()
			cmd.Wait()
			if ctx.Err() == nil || len(frames) == 0 {
				v.failed.Store(true)
			}
		}()
		in := bufio.NewReaderSize(out, 1<<16)
		for {
			f := img.New(w, h, 3)
			if _, err := io.ReadFull(in, f.Pix); err != nil {
				return
			}
			select {
			case frames <- f:
			case <-ctx.Done():
				return
			}
		}
	}(v.frames, v.spec.w, v.spec.h)
}

package link

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

const (
	maxMedia   = 25 << 20
	mediaRetry = 60.0
)

var (
	safeFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	sha      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// wanted is the pictures uploaded on XI Booking that aren't in the media folder yet.
type wanted struct {
	files   map[string]string  // name -> SHA-256
	retryAt map[string]float64 // after a failed download
	listing int                // the newest list being checked
	busy    bool
	sums    map[string]sum // only for the goroutine that checks: one at a time
	turn    chan struct{}
}

type sum struct {
	at   time.Time
	size int64
	sha  string
}

func newWanted() wanted {
	return wanted{retryAt: map[string]float64{}, sums: map[string]sum{}, turn: make(chan struct{}, 1)}
}

// list compares XI Booking's list with the folder. Reading whole pictures takes a moment, so not where the lights are
// drawn.
func (w *wanted) list(l *Link, items []MediaFile) {
	folder := l.eng.MediaDir()
	w.listing++
	n, sums, turn := w.listing, w.sums, w.turn
	l.do(func() func() {
		turn <- struct{}{}
		defer func() { <-turn }()
		files := map[string]string{}
		for _, it := range items {
			it.SHA256 = strings.ToLower(it.SHA256)
			if safeFile.MatchString(it.File) && engine.IsMedia(it.File) && sha.MatchString(it.SHA256) && it.Size <= maxMedia &&
				fileSHA(sums, filepath.Join(folder, it.File)) != it.SHA256 {
				files[it.File] = it.SHA256
			}
		}
		return func() {
			if n == w.listing { // one deleted on XI Booking since is no longer asked for
				w.files = files
			}
		}
	})
}

// fileSHA is "" when the file isn't there. A file that hasn't changed isn't read twice.
func fileSHA(sums map[string]sum, path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if s := sums[path]; s.sha != "" && s.at.Equal(st.ModTime()) && s.size == st.Size() {
		return s.sha
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	s := sum{st.ModTime(), st.Size(), hex.EncodeToString(h.Sum(nil))}
	sums[path] = s
	return s.sha
}

// fetch downloads the next one, one at a time.
func (w *wanted) fetch(l *Link, t float64) {
	if w.busy || len(w.files) == 0 {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(w.files)) {
		if w.retryAt[name] > t {
			continue
		}
		want, token, folder := w.files[name], l.token(), l.eng.MediaDir()
		w.busy = true
		l.do(func() func() {
			data, err := l.server.media(token, name)
			if err == nil {
				err = saveMedia(folder, name, want, data)
			}
			return func() {
				w.busy = false
				if err != nil {
					w.retryAt[name] = l.eng.Mono() + mediaRetry
					l.said.Say("picture "+name, "can't be fetched: "+err.Error())
					return
				}
				delete(w.retryAt, name)
				l.said.Say("picture "+name, "")
				if w.files[name] == want {
					delete(w.files, name)
				}
				l.dirty = true
			}
		})
		return
	}
}

// saveMedia writes under another name first, so half a file never plays.
func saveMedia(folder, name, want string, data []byte) error {
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != want {
		return errors.New("the file didn't match")
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	part := filepath.Join(folder, "."+name+".part")
	if err := os.WriteFile(part, data, 0o644); err != nil {
		return err
	}
	return os.Rename(part, filepath.Join(folder, name))
}

// Package update finds and fetches new versions. GitHub Actions puts them on this repository's release tagged
// "xi-lighting"; the Python app's updates come from "latest" and never meet these.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/web"
)

const (
	releaseURL = "https://api.github.com/repos/sophixi/xi-arcnet-pattern-master/releases/tags/xi-lighting"
	asset      = "xi-lighting.exe"
	maxSize    = 200 << 20
	testFor    = 2 * time.Minute
)

// Release is a published version.
type Release struct {
	Version string
	url     string
	size    int64
	sha256  string
}

// Source is where versions come from.
type Source struct {
	URL    string
	Client *http.Client
}

// GitHub is the real one.
func GitHub() *Source { return &Source{releaseURL, web.Client(10 * time.Minute)} }

func (s *Source) get(url string) (*http.Response, error) {
	r, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "XI-Pattern-Master")
	r.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	res, err := s.Client.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("GitHub answered %d", res.StatusCode)
	}
	return res, nil
}

// Latest is the newest published version.
func (s *Source) Latest() (*Release, error) {
	res, err := s.get(s.URL)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var got struct {
		Commit string `json:"target_commitish"`
		Assets []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Size   int64  `json:"size"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&got); err != nil {
		return nil, err
	}
	for _, a := range got.Assets {
		if a.Name != asset {
			continue
		}
		sum, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok || got.Commit == "" {
			return nil, errors.New("the new version has no checksum")
		}
		return &Release{got.Commit, a.URL, a.Size, strings.ToLower(sum)}, nil
	}
	return nil, errors.New("the release has no Windows program yet")
}

// Fetch downloads a version into dir, checks that it's the file GitHub lists, and has it test itself.
func (s *Source) Fetch(r *Release, dir string) (program string, err error) {
	res, err := s.get(r.url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	program = filepath.Join(dir, asset)
	f, err := os.OpenFile(program, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(res.Body, maxSize))
	if err := errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if n != r.size {
		return "", errors.New("the download was cut short")
	}
	if hex.EncodeToString(sum.Sum(nil)) != r.sha256 {
		return "", errors.New("the download doesn't match GitHub's checksum")
	}
	ctx, stop := context.WithTimeout(context.Background(), testFor)
	defer stop()
	if out, err := exec.CommandContext(ctx, program, "selftest").CombinedOutput(); err != nil {
		return "", fmt.Errorf("it failed its own test (%v) %s", err, lastLine(out))
	}
	return program, nil
}

func lastLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	s = s[strings.LastIndexByte(s, '\n')+1:]
	return s[:min(len(s), 120)]
}

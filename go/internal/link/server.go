package link

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	webpkg "github.com/sophixi/xi-arcnet-pattern-master/go/internal/web"
)

const (
	timeout         = 8 * time.Second
	downloadTimeout = 2 * time.Minute
	maxAnswer       = 16 << 20
	maxSongs        = 64 << 20 // sticks can have 20,000 tracks
)

// errUnknownKey: XI Booking no longer knows this PC.
var errUnknownKey = errors.New("this PC's key isn't known any more")

// refused is XI Booking answering with an error.
type refused struct{ code int }

func (r refused) Error() string { return fmt.Sprintf("it answered with error %d", r.code) }

// server is XI Booking. Its methods run on background goroutines.
type server interface {
	pair(key string) (pairAnswer, error) // no key = ask for a new code
	sync(token, known string) (*State, error)
	post(token string, body any) error
	media(token, file string) ([]byte, error)
	songs(token string) ([]byte, error)    // the list of song light shows
	song(token, id string) ([]byte, error) // one of them
	sign(token, socket, channel string) (string, error)
	clock() (at time.Time, heard time.Time) // its last answer's time, and when that was here; zero = none yet
}

type pairAnswer struct {
	Key     string `json:"key"`
	Code    string `json:"code"`
	Minutes int    `json:"minutes"`
	State   string `json:"state"`
	Token   string `json:"token"`
}

// web is the real one.
type web struct {
	url     string
	version string
	heard   atomic.Pointer[[2]time.Time]
}

func (w *web) do(method, path, token string, body any, wait time.Duration, limit int64) ([]byte, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequest(method, w.url+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "XI-Pattern-Master/"+w.version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	asked := time.Now()
	res, err := webpkg.Client(wait).Do(req)
	if err != nil {
		var ue *url.Error // its own words repeat the whole address
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, err
	}
	defer res.Body.Close()
	if at, err := http.ParseTime(res.Header.Get("Date")); err == nil && res.Header.Get("Age") == "" {
		// whole seconds, so half a second later on average; heard half way between asking and the answer
		w.heard.Store(&[2]time.Time{at.Add(500 * time.Millisecond), asked.Add(time.Since(asked) / 2)})
	}
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return nil, errUnknownKey
	case res.StatusCode >= 300:
		return nil, refused{res.StatusCode}
	}
	got, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil && int64(len(got)) > limit {
		err = errors.New("the answer is too big")
	}
	return got, err
}

func (w *web) ask(method, path, token string, body, answer any) error {
	got, err := w.do(method, path, token, body, timeout, maxAnswer)
	if err != nil {
		return err
	}
	return json.Unmarshal(got, answer)
}

func (w *web) pair(key string) (a pairAnswer, err error) {
	if key == "" {
		err = w.ask("POST", pairPath, "", struct{}{}, &a)
	} else {
		err = w.ask("GET", pairPath+"?key="+url.QueryEscape(key), "", nil, &a)
	}
	return a, err
}

func (w *web) sync(token, known string) (*State, error) {
	s := new(State)
	return s, w.ask("GET", devicePath+"?v="+url.QueryEscape(known), token, nil, s)
}

func (w *web) post(token string, body any) error {
	_, err := w.do("POST", devicePath, token, body, timeout, maxAnswer)
	return err
}

func (w *web) media(token, file string) ([]byte, error) {
	return w.do("GET", mediaPath+"?file="+url.QueryEscape(file), token, nil, downloadTimeout, maxMedia)
}

func (w *web) songs(token string) ([]byte, error) {
	return w.do("GET", songsPath, token, nil, downloadTimeout, maxSongs)
}

func (w *web) song(token, id string) ([]byte, error) {
	return w.do("GET", songsPath+"?songId="+url.QueryEscape(id), token, nil, timeout, maxAnswer)
}

func (w *web) sign(token, socket, channel string) (string, error) {
	var a struct {
		Auth string `json:"auth"`
	}
	err := w.ask("POST", pushPath, token, map[string]string{"socket_id": socket, "channel_name": channel}, &a)
	if err == nil && a.Auth == "" {
		err = errors.New("XI Venue Management didn't sign the channel")
	}
	return a.Auth, err
}

func (w *web) clock() (at, heard time.Time) {
	if h := w.heard.Load(); h != nil {
		return h[0], h[1]
	}
	return at, heard
}

package page

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/link"
)

func TestPage(t *testing.T) {
	var taps []link.Tap
	s := New(func() any { return map[string]string{"current": "s1"} }, func(t link.Tap) bool { taps = append(taps, t); return true })
	now := time.Date(2098, 1, 1, 22, 0, 0, 0, time.UTC)
	s.now, s.port = func() time.Time { return now }, 0
	s.Configure(nil, "127.0.0.1")
	if s.URL() != "" {
		t.Fatal("no PIN, no page")
	}
	sum := sha256.Sum256([]byte("abc:4321"))
	pin := &link.PIN{Salt: "abc", Hash: hex.EncodeToString(sum[:])}
	s.Configure(pin, "127.0.0.1")
	url := s.URL()
	key, own := "", true
	call := func(method, path, body string) (int, string, *http.Response) {
		r, _ := http.NewRequest(method, url+path, strings.NewReader(body))
		if own {
			r.Header.Set("X-XI", "1")
		}
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.AddCookie(&http.Cookie{Name: cookie, Value: key})
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), res
	}
	want := func(method, path, body string, code int, says string) *http.Response {
		t.Helper()
		got, text, res := call(method, path, body)
		if got != code || !strings.Contains(text, says) {
			t.Fatalf("%s %s %s: %d %.200s, want %d %s", method, path, body, got, text, code, says)
		}
		return res
	}
	if res := want("GET", "/", "", 200, "<title>Lights (local)</title>"); res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("Content-Security-Policy") == "" {
		t.Fatal(res.Header)
	}
	want("GET", "/state", "", 401, "signIn")
	want("GET", "/settings", "", 404, "")
	want("POST", "/tap", `{"kind":"back"}`, 401, "signIn")
	want("POST", "/login", `nonsense`, 400, "")
	want("POST", "/login", `{"pin":"`+strings.Repeat("1", 5000)+`"}`, 400, "")
	own = false
	want("POST", "/login", `{"pin":"4321"}`, 403, "Not allowed")
	own = true
	for range maxWrong - 1 {
		want("POST", "/login", `{"pin":"0000"}`, 403, "isn't right")
	}
	want("POST", "/login", `{"pin":"0000"}`, 403, "locked")
	want("POST", "/login", `{"pin":"4321"}`, 403, "Too many")
	now = now.Add(lockFor + time.Second)
	c := want("POST", "/login", `{"pin":"4321"}`, 200, "ok").Cookies()[0]
	if c.Name != cookie || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 12*3600 {
		t.Fatal(c)
	}
	key = c.Value
	want("GET", "/state", "", 200, `"current":"s1"`)
	want("POST", "/tap", `{"kind":"scene","sceneId":"s1","snap":true}`, 200, "ok")
	want("POST", "/tap", `{"kind":"master","level":140}`, 200, "ok")
	want("POST", "/tap", `{"kind":"master","level":"x"}`, 400, "")
	want("POST", "/tap", `{"kind":"launch"}`, 400, "")
	if len(taps) != 2 || taps[0] != (link.Tap{Kind: "scene", SceneID: "s1", Snap: true}) || taps[1].Level != 100 {
		t.Fatal(taps)
	}
	now = now.Add(session + time.Second)
	want("GET", "/state", "", 401, "signIn")
	s.Configure(pin, "127.0.0.1")
	if s.URL() != url {
		t.Fatal("the same settings must change nothing")
	}
	s.Configure(nil, "127.0.0.1")
	if _, err := http.Get(url); err == nil || s.URL() != "" {
		t.Fatal("it must stop when the PIN is cleared")
	}
	for ip, ok := range map[string]bool{"192.168.1.50": true, "10.4.0.2": true, "2.0.0.10": false, "8.8.8.8": false, "127.0.0.1": false, "": false, "192.168.1.9": false} {
		if Usable(ip, "192.168.1.9") != ok {
			t.Error(ip, !ok)
		}
	}
}

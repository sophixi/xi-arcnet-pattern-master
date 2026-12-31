package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/keeper"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/link"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/update"
)

func start(t *testing.T, root, version string, change func(*App)) (a *App, stop func() error) {
	a = New(Options{Root: root, Version: version, Pages: true})
	quit, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- a.Run(quit) }()
	if !a.ask(func() { change(a) }) {
		t.Fatal("it didn't start")
	}
	return a, func() error {
		select {
		case err := <-done:
			return err
		default:
		}
		close(quit)
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("it doesn't stop")
			return nil
		}
	}
}

func get(t *testing.T, a *App, method, path, host, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	r.Header.Set("X-XI", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.pc(w, r)
	return w.Code, w.Body.String()
}

func TestRunsAndSaves(t *testing.T) {
	root := t.TempDir()
	a, stop := start(t, root, "dev", func(a *App) { a.link.Tap(link.Tap{Kind: "master", Level: 40}) })
	code, state := get(t, a, "GET", "/state", "127.0.0.1:8786", "")
	if code != 200 || !strings.Contains(state, `"version":"dev"`) || !strings.Contains(state, `"ip":"2.0.0.200"`) {
		t.Fatal(code, state)
	}
	if code, page := get(t, a, "GET", "/", "localhost:8786", ""); code != 200 || !strings.Contains(page, "XI Lighting") {
		t.Fatal(code)
	}
	if code, _ := get(t, a, "GET", "/state", "evil.example:8786", ""); code != 403 {
		t.Fatal("another name for this PC must be refused:", code)
	}
	for range 50 { // while it saves and draws: the race detector watches
		a.tap(link.Tap{Kind: "blackout", On: true})
		a.look()
		time.Sleep(30 * time.Millisecond)
	}
	b, _ := os.ReadFile(a.settings())
	if !strings.Contains(string(b), `"master_level": 0.4`) {
		t.Fatal("not saved while it runs")
	}
	a.tap(link.Tap{Kind: "master", Level: 70})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	a, stop = start(t, root, "dev", func(*App) {})
	if a.eng.Cfg.MasterLevel != 0.7 {
		t.Fatal("the last change is lost:", a.eng.Cfg.MasterLevel)
	}
	stop()
}

// release is GitHub with one program on it.
func release(program []byte, digest string) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file" {
			w.Write(program)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"target_commitish": "v2", "assets": []any{map[string]any{
			"name": "xi-lighting.exe", "browser_download_url": srv.URL + "/file", "size": len(program), "digest": "sha256:" + digest}}})
	}))
	return srv
}

func TestUpdates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script here")
	}
	good := []byte("#!/bin/sh\n[ \"$1\" = selftest ]\n")
	sum := sha256.Sum256(good)
	broken := []byte("#!/bin/sh\necho no good\nexit 1\n")
	brokenSum := sha256.Sum256(broken)
	for name, c := range map[string]struct {
		program []byte
		digest  string
		says    string // "" = it installs
	}{
		"good":    {good, hex.EncodeToString(sum[:]), ""},
		"changed": {good, strings.Repeat("0", 64), "checksum"},
		"broken":  {broken, hex.EncodeToString(brokenSum[:]), "no good"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := release(c.program, c.digest)
			defer srv.Close()
			root := t.TempDir()
			a, stop := start(t, root, "v1", func(a *App) {
				a.updates.source = &update.Source{URL: srv.URL, Client: srv.Client()}
				a.eng.Cfg.AutoUpdate, a.eng.Cfg.UpdateHour, a.eng.Cfg.LastUpdateCheck = true, 0, ""
			})
			var err error
			said := ""
			for end := time.Now().Add(8 * time.Second); time.Now().Before(end) && said == ""; time.Sleep(50 * time.Millisecond) {
				if !a.ask(func() {
					if strings.Contains(a.link.UpdateMessage, "not installed") {
						said = a.link.UpdateMessage
					}
				}) {
					break
				}
			}
			err = stop()
			v := keeper.Read(root)
			if c.says == "" {
				if !errors.Is(err, ErrRestart) || v.Current != "v2" || !v.Trial {
					t.Fatalf("%v %+v %s", err, v, said)
				}
				if exec.Command(keeper.Program(root, "v2"), "selftest").Run() != nil {
					t.Fatal("not in place")
				}
			} else if err != nil || v.Current != "" || !strings.Contains(said, c.says) {
				t.Fatalf("%v %+v %q", err, v, said)
			}
			if _, err := os.Stat(filepath.Join(root, "download", "xi-lighting.exe")); c.says == "" && err == nil {
				t.Fatal("left lying around")
			}
		})
	}
}

func TestSelfTest(t *testing.T) {
	if err := SelfTest(); err != nil {
		t.Fatal(err)
	}
}

// What XI Booking is told is wrong, and that it ends.
func TestTrouble(t *testing.T) {
	t.Setenv(keeper.Stopped, "it hung")
	a := New(Options{Root: t.TempDir(), Version: "dev", Send: true})
	if p := a.trouble(); !strings.Contains(p, "it hung") {
		t.Fatalf("%q", p)
	}
	a.started = a.started.Add(-stoppedFor)
	if p := a.trouble(); p != "" {
		t.Fatalf("%q", p)
	}
	for i := range cutAfter {
		if p := a.trouble(); p != "" {
			t.Fatalf("after %d seconds: %q", i, p)
		}
		a.net.Errors["2.0.0.200"] = "no way there"
		a.sent()
	}
	if p := a.trouble(); !strings.Contains(p, "2.0.0.200") {
		t.Fatalf("%q", p)
	}
	if a.sent(); a.trouble() != "" {
		t.Fatal("still trouble")
	}
}

package link

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

// booking is a small XI Booking with its push service, over real connections.
type booking struct {
	t       *testing.T
	mu      sync.Mutex
	paired  bool
	down    bool
	forgot  bool
	version int
	scene   string
	media   []byte
	posts   []map[string]any
	syncs   int
	tell    chan int // versions to push
}

func (b *booking) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/push" {
		b.push(w, r)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		w.WriteHeader(503)
		return
	}
	say := func(v any) { json.NewEncoder(w).Encode(v) }
	if r.URL.Path == pairPath {
		switch {
		case r.Method == "POST":
			say(map[string]any{"key": "secret key&", "code": "ABC123", "minutes": 15})
		case r.URL.Query().Get("key") != "secret key&":
			w.WriteHeader(404)
		case b.paired:
			say(map[string]any{"state": "connected", "token": "tok"})
		default:
			say(map[string]any{"state": "waiting"})
		}
		return
	}
	if r.Header.Get("Authorization") != "Bearer tok" || b.forgot {
		w.WriteHeader(401)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET " + devicePath:
		b.syncs++
		now := fmt.Sprintf("%d.1", b.version)
		if r.URL.Query().Get("v") == now {
			say(map[string]any{"changed": false, "version": now})
			return
		}
		sum := sha256.Sum256(b.media)
		say(map[string]any{"changed": true, "version": now, "sceneId": b.scene, "master": 1, "claim": 0, "pollSeconds": 60,
			"scenes": []any{map[string]any{"id": "red", "name": "Red", "fadeSeconds": 0, "looks": map[string]any{"z": map[string]any{"mode": "solid", "color": "#ff0000"}}},
				map[string]any{"id": "blue", "name": "Blue", "fadeSeconds": 0, "looks": map[string]any{"z": map[string]any{"mode": "solid", "color": "#0000ff"}}}},
			"push":  map[string]any{"provider": "pusher", "key": "abcdef1234", "cluster": "us3", "channel": "private-xi-lighting-xi"},
			"media": []any{map[string]any{"file": "logo.png", "sha256": hex.EncodeToString(sum[:]), "size": len(b.media)}}})
	case "POST " + devicePath:
		var p map[string]any
		json.NewDecoder(r.Body).Decode(&p)
		b.posts = append(b.posts, p)
		say(map[string]any{"ok": true})
	case "GET " + mediaPath:
		if r.URL.Query().Get("file") != "logo.png" {
			w.WriteHeader(404)
			return
		}
		w.Write(b.media)
	case "POST " + pushPath:
		var p map[string]string
		json.NewDecoder(r.Body).Decode(&p)
		say(map[string]any{"auth": "signed " + p["socket_id"] + " " + p["channel_name"]})
	default:
		w.WriteHeader(404)
	}
}

func (b *booking) push(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx := context.Background()
	send := func(event, channel string, data any) error {
		inner, _ := json.Marshal(data)
		out, _ := json.Marshal(map[string]any{"event": event, "channel": channel, "data": string(inner)})
		return ws.Write(ctx, websocket.MessageText, out)
	}
	send("pusher:connection_established", "", map[string]any{"socket_id": "1.2", "activity_timeout": 120})
	_, got, err := ws.Read(ctx)
	if err != nil {
		return // it couldn't get a signature: the internet is out
	}
	if !strings.Contains(string(got), "signed 1.2 private-xi-lighting-xi") {
		b.t.Error("not signed:", string(got))
	}
	send("pusher_internal:subscription_succeeded", "private-xi-lighting-xi", map[string]any{})
	for v := range b.tell {
		if v < 0 || send("change", "private-xi-lighting-xi", map[string]any{"v": v}) != nil {
			return
		}
	}
}

func (b *booking) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *booking) count(match func(map[string]any) bool) (n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.posts {
		if match(p) {
			n++
		}
	}
	return n
}

func TestWithABooking(t *testing.T) {
	b := &booking{t: t, version: 1, scene: "red", media: []byte("not really a picture"), tell: make(chan int)}
	srv := httptest.NewServer(b)
	defer srv.Close()
	cfg, err := config.Parse(map[string]any{"config_version": 2, "booking_url": srv.URL, "zones": []any{
		map[string]any{"id": "z", "name": "Z", "ip": "2.0.0.200", "enabled": true, "rows": 1, "cols": 1, "layout": "RGB"}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := packets{}
	e := engine.New(cfg, dir, out)
	defer e.Close()
	l := New(e, noBoxes{}, "test")
	defer l.Stop()
	l.Push.url = func(PushInfo) string { return strings.Replace(srv.URL, "http", "ws", 1) + "/push" }
	l.Push.wait = []time.Duration{50 * time.Millisecond}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			l.Tick()
			e.Tick(0.005)
			if ok() {
				return
			}
		}
		t.Fatalf("never: %s (%s; %s)", what, l.Status, l.Message)
	}
	color := func(r, g, b byte) bool {
		d := out["2.0.0.200 0:0:0"]
		return len(d) >= 3 && d[0] == r && d[1] == g && d[2] == b
	}

	l.StartPairing()
	until("a code", func() bool { return l.PairCode == "ABC123" })
	b.set(func() { b.paired = true })
	until("paired", func() bool { return l.Status == Paired && cfg.BookingToken == "tok" })
	until("the scene", func() bool { return color(255, 0, 0) })
	until("push", l.Push.Connected)
	until("the picture", func() bool {
		got, _ := os.ReadFile(filepath.Join(dir, "media", "logo.png"))
		return string(got) == string(b.media)
	})
	until("a report", func() bool {
		return b.count(func(p map[string]any) bool { s, ok := p["status"].(map[string]any); return ok && s["sceneId"] == "red" }) > 0
	})

	b.set(func() { b.version, b.scene = 2, "blue" })
	at := time.Now()
	b.tell <- 2
	until("the pushed scene", func() bool { return color(0, 0, 255) })
	if d := time.Since(at); d > time.Second {
		t.Fatal("a pushed change took", d)
	}
	until("applied", func() bool {
		return b.count(func(p map[string]any) bool { a, ok := p["applied"].(map[string]any); return ok && a["version"] == 2.0 }) > 0
	})

	// the internet goes: taps on the backup page wait, and nothing XI Booking had before undoes them
	b.set(func() { b.down = true })
	b.tell <- -1
	until("push gone", func() bool { return !l.Push.Connected() })
	if !l.Tap(Tap{Kind: "scene", SceneID: "red", Snap: true}) {
		t.Fatal("tap")
	}
	until("the tapped scene", func() bool { return color(255, 0, 0) })
	local := func(p map[string]any) bool { return p["localChange"] != nil }
	l.nextSync = 0
	until("trouble", func() bool { return len(l.reports) == 1 && !l.reporting })
	if b.count(local) != 0 {
		t.Fatal("it can't have arrived")
	}
	b.set(func() { b.down, b.version, b.scene = false, 3, "red" })
	l.reports[0].next = 0
	until("the tap recorded", func() bool { return b.count(local) == 1 && len(l.reports) == 0 })
	if !color(255, 0, 0) {
		t.Fatal("undone")
	}

	b.set(func() { b.forgot = true })
	l.nextSync = 0
	until("told to pair again", func() bool { return l.Status == Off })
	if !color(255, 0, 0) || cfg.BookingToken != "" {
		t.Fatal("the lights keep their look when the PC is disconnected")
	}
}

func TestTappedTempo(t *testing.T) {
	r := &rig{dir: t.TempDir(), t: 1e9}
	r.begin(t, map[string]any{"config_version": 2})
	tapped := func() (float64, float64) {
		bpm, beats, _ := r.eng.Tracker.Tapped()
		return bpm, math.Round((beats-math.Floor(beats))*1000) / 1000
	}
	say := func(version string, in *TempoIn, beatAt float64) {
		r.synced(&State{Changed: true, Version: version, Tempo: in, beatAt: beatAt}, nil)
	}
	say("1", &TempoIn{BPM: 120, ID: "a"}, r.t-0.1)
	if bpm, at := tapped(); bpm != 120 || at != 0.2 {
		t.Fatal(bpm, at)
	}
	say("2", &TempoIn{BPM: 120, ID: "a"}, r.t-0.3) // the same tap in a later answer
	if _, at := tapped(); at != 0.2 {
		t.Fatal("the same tap moved the beat:", at)
	}
	say("3", &TempoIn{BPM: 900, ID: "b"}, r.t)
	if bpm, at := tapped(); bpm != maxTempo || at != 0 {
		t.Fatal(bpm, at)
	}
	r.Mode = Local
	say("4", nil, 0)
	if bpm, _ := tapped(); bpm != maxTempo {
		t.Fatal("local control keeps the last tempo")
	}
	r.GoRemote()
	if bpm, _ := tapped(); bpm != 0 {
		t.Fatal("no tempo any more, but still", bpm)
	}
}

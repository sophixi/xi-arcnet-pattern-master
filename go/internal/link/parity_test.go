package link

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
)

// What the Python app did, recorded by testdata/golden_link.py.
type golden struct {
	Files    map[string][]byte
	Sessions []struct {
		Name   string
		Config map[string]any
		Start  float64
		Steps  []struct {
			Op     string
			State  json.RawMessage
			Tap    map[string]any
			Code   int
			Did    bool
			Frames int
			Want   map[string]any
		}
	}
}

func loadGolden(t testing.TB) (g golden) {
	path := os.Getenv("XI_GOLDEN")
	if path == "" {
		path = "testdata/golden_link.json.gz"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(z).Decode(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

func asJSON(t testing.TB, v any) (out any) {
	b, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type noBoxes struct{}

func (noBoxes) Watch([]string)                   {}
func (noBoxes) Health(string) string             { return "unknown" }
func (noBoxes) Report(ip string) boxes.Report    { return boxes.Report{IP: ip} }
func (noBoxes) Stage(map[string][]int)           {}
func (noBoxes) Consoles() []boxes.Console        { return nil }
func (noBoxes) Settled() bool                    { return true }
func (noBoxes) TakeBack()                        {}
func (noBoxes) Find(string, []string) boxes.Scan { return boxes.Scan{} }

// silent is XI Booking when nothing is asked of it.
type silent struct{}

var errOffline = errors.New("offline")

func (silent) pair(string) (pairAnswer, error)             { return pairAnswer{}, errOffline }
func (silent) sync(string, string) (*State, error)         { return nil, errOffline }
func (silent) post(string, any) error                      { return errOffline }
func (silent) media(string, string) ([]byte, error)        { return nil, errOffline }
func (silent) songs(string) ([]byte, error)                { return nil, errOffline }
func (silent) song(string, string) ([]byte, error)         { return nil, errOffline }
func (silent) sign(string, string, string) (string, error) { return "", errOffline }
func (silent) clock() (a, b time.Time)                     { return }

type packets map[string][]byte

func key(ip string, port int) string { return ip + " " + config.PortName(port) }

func (p packets) Send(ip string, port int, data []byte) { p[key(ip, port)] = bytes.Clone(data) }
func (p packets) End()                                  {}

type rig struct {
	*Link
	dir string
	t   float64
	out packets

	micros atomic.Int64
}

// wall is also read by the link's helpers, beside the test.
func (r *rig) wall() time.Time { return time.UnixMicro(r.micros.Load()) }

func (r *rig) step(seconds float64) {
	r.t += seconds
	r.micros.Store(int64(math.Round(r.t * 1e6)))
}

func (r *rig) begin(t testing.TB, settings any) {
	cfg, err := config.Parse(settings)
	if err != nil {
		t.Fatal(err)
	}
	r.out = packets{}
	r.step(0)
	e := engine.New(cfg, r.dir, r.out)
	e.AsPython = true
	clock := func() float64 { return r.t }
	e.Clock, e.Mono = clock, clock
	e.Tracker.Clock = func() float64 { return float64(r.micros.Load()) / 1e6 } // requests in the background read it too
	l := New(e, noBoxes{}, "test")
	l.server, l.now = silent{}, r.wall
	l.cueCheck, l.cueMono = r.wall(), r.t
	r.Link = l
}

func readTap(m map[string]any) Tap {
	t := Tap{Kind: m["kind"].(string)}
	t.SceneID, _ = m["sceneId"].(string)
	t.Name, _ = m["name"].(string)
	t.Target, _ = m["target"].(string)
	t.Snap, _ = m["snap"].(bool)
	t.On, _ = m["on"].(bool)
	n, _ := m["level"].(float64)
	t.Level = int(n)
	return t
}

func TestParity(t *testing.T) {
	g := loadGolden(t)
	for _, s := range g.Sessions {
		t.Run(s.Name, func(t *testing.T) {
			t.Parallel()
			r := &rig{dir: t.TempDir(), t: s.Start}
			os.Mkdir(filepath.Join(r.dir, "media"), 0o755)
			for name, data := range g.Files {
				os.WriteFile(filepath.Join(r.dir, "media", name), data, 0o644)
			}
			r.begin(t, s.Config)
			for n, step := range s.Steps {
				switch step.Op {
				case "sync":
					st := new(State)
					if err := json.Unmarshal(step.State, st); err != nil {
						t.Fatal(err)
					}
					r.synced(st, nil)
				case "tap":
					if did := r.Tap(readTap(step.Tap)); did != step.Did {
						t.Fatalf("step %d tap %v: did %v, Python %v", n, step.Tap, did, step.Did)
					}
				case "local":
					r.Mode = Local
					r.eng.SetAutopilot(engine.Autopilot{})
					r.eng.Flash = nil
				case "remote":
					r.GoRemote()
				case "reported":
					switch step.Code {
					case 0:
						r.reported(nil)
					case 1:
						r.reported(errOffline)
					default:
						r.reported(refused{step.Code})
					}
				case "restart":
					saved := asJSON(t, r.eng.Cfg)
					r.eng.Close()
					r.begin(t, saved)
				}
				for range step.Frames {
					r.step(0.1)
					clear(r.out)
					r.eng.Tick(0.1)
					if p := r.eng.Problem(); p != "" && !strings.HasPrefix(p, "The scheduled scene") {
						t.Fatalf("step %d: %s", n, p)
					}
					r.fireCues(r.cueNow())
				}
				if t.Failed() || !r.compare(t, step.Want) {
					look, _ := json.Marshal(step.State)
					t.Fatalf("after step %d of %d: %s %v\n%s", n, len(s.Steps), step.Op, step.Tap, look)
				}
			}
			r.eng.Close()
		})
	}
}

func (r *rig) compare(t *testing.T, want map[string]any) bool {
	same := true
	check := func(what string, got, want any) {
		if got = asJSON(t, got); !reflect.DeepEqual(got, want) {
			same = false
			a, _ := json.Marshal(got)
			b, _ := json.Marshal(want)
			t.Errorf("%s\nGo     %s\nPython %s", what, a, b)
		}
	}
	st := asJSON(t, r.status()).(map[string]any)
	if set, ok := st["settings"].(map[string]any); ok {
		delete(set, "art_sync") // only here, not in Python
	}
	for k, v := range want["status"].(map[string]any) {
		if k != "zones" {
			check("status "+k, st[k], v)
			continue
		}
		zones, _ := st[k].([]any)
		for i, z := range v.([]any) {
			if i < len(zones) {
				check("status zone", zones[i], z)
			}
		}
		check("zones", len(zones), float64(len(v.([]any))))
	}
	sent := want["sent"].([]any)
	check("universes sent", len(r.out), float64(len(sent)))
	for _, s := range sent {
		s := s.([]any)
		k := key(s[0].(string), int(s[1].(float64)))
		data, _ := base64.StdEncoding.DecodeString(s[2].(string))
		got := r.out[k]
		if len(got) != len(data) {
			t.Errorf("%s: %d channels, Python %d", k, len(got), len(data))
			same = false
			continue
		}
		for i := range data {
			if d := int(got[i]) - int(data[i]); d < -3 || d > 3 {
				t.Errorf("%s channel %d: %d, Python %d", k, i+1, got[i], data[i])
				same = false
				break
			}
		}
	}
	poll := r.boxIPs()
	if poll == nil {
		poll = []string{}
	}
	check("boxes asked", poll, want["poll"])
	reports := []any{}
	for _, rep := range r.reports {
		if rep.cue != "" {
			reports = append(reports, []any{"cue", rep.cue})
		} else {
			reports = append(reports, []any{"local", rep.change.What})
		}
	}
	check("reports", reports, want["reports"])
	cfg := r.eng.Cfg
	check("scene", cfg.CurrentScene, want["current"])
	check("master", cfg.MasterLevel, want["master"])
	check("areas", cfg.AreaLevels, want["areas"])
	check("beat", r.eng.Beat, want["beat"])
	check("claim", cfg.LinkClaim, want["claim"])
	check("autopilot", r.pilotOn(), want["pilot"])
	check("frames watched", len(r.eng.WatchFrames), want["watching"])
	looks := map[string]any{}
	for _, z := range cfg.Zones {
		looks[z.ID] = z.Look
	}
	check("looks", looks, want["looks"])
	page := asJSON(t, r.Page()).(map[string]any)
	if page["quick"] == "" {
		page["quick"] = nil
	}
	ids := []any{}
	for _, s := range page["scenes"].([]any) {
		ids = append(ids, s.(map[string]any)["id"])
	}
	check("page scenes", ids, want["pages"])
	for k, v := range want["page"].(map[string]any) {
		check("page "+k, page[k], v)
	}
	return same
}

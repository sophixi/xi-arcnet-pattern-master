package engine

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// What the Python app did, recorded by testdata/golden.py.
type golden struct {
	Looks [][2]map[string]any
	Shows []struct {
		Name   string
		Config map[string]any
		Normal map[string]any
		Venue  map[string]any
		Files  map[string][]byte
		Ticks  []struct {
			DT    float64
			Do    []step
			Grids [][]byte
			Sent  [][3]any
		}
	}
}

type step struct {
	Op    string
	Zone  int
	Look  any
	Fade  *float64
	Start *float64
	ID    string
	Keep  []string
	Beat  map[string]any
	Data  []byte
	Pilot *struct {
		Scenes []string
		Loops  int
		BPM    float64
	}
	Test   *Test
	Aim    *Aim
	Flash  *Flash
	Config map[string]any
	Entry  string
	Name   string
	Value  bool
}

func loadGolden(t testing.TB) (g golden) {
	path := os.Getenv("XI_GOLDEN")
	if path == "" {
		path = "testdata/golden.json.gz"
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

type sentPacket struct {
	place
	data []byte
}

type recorder struct{ sent []sentPacket }

func (r *recorder) Send(ip string, port int, data []byte) {
	r.sent = append(r.sent, sentPacket{place{ip, port}, bytes.Clone(data)})
}
func (r *recorder) End() {}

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

func must(t testing.TB, v any) *config.Config {
	c, err := config.Parse(v)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func keepSet(ids []string) map[string]bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func TestParityLooks(t *testing.T) {
	for _, l := range loadGolden(t).Looks {
		if got := asJSON(t, config.ParseLook(l[0])); !reflect.DeepEqual(got, any(l[1])) {
			for k, v := range l[1] {
				if g := got.(map[string]any)[k]; !reflect.DeepEqual(g, v) {
					t.Errorf("%s from %v: Go %v, Python %v", k, l[0][k], g, v)
				}
			}
			for k := range got.(map[string]any) {
				if _, ok := l[1][k]; !ok {
					t.Errorf("%s: only in Go", k)
				}
			}
		}
	}
}

func do(t testing.TB, e *Engine, s step) {
	cfg := e.Cfg
	switch s.Op {
	case "look":
		fade := 0.0
		if s.Fade != nil {
			fade = *s.Fade
		}
		e.SetLook(&cfg.Zones[s.Zone], config.ParseLook(s.Look), fade, s.Start)
	case "scene":
		e.ApplyScene(s.ID, s.Fade, keepSet(s.Keep), nil)
	case "beat":
		e.Beat = beat.Parse(s.Beat)
	case "packet":
		e.Tracker.Feed(s.Data)
	case "autopilot":
		if s.Pilot == nil {
			e.SetAutopilot(Autopilot{})
			return
		}
		e.SetAutopilot(Autopilot{Scenes: s.Pilot.Scenes, Loops: s.Pilot.Loops, BPM: s.Pilot.BPM, Keep: keepSet(s.Keep)})
	case "test":
		e.Test = s.Test
	case "aim":
		e.Aim = s.Aim
	case "flash":
		e.Flash = s.Flash
	case "config":
		had := map[string]bool{}
		for _, z := range cfg.Zones {
			had[z.ID] = true
		}
		*cfg = *must(t, s.Config)
		for _, z := range cfg.Zones {
			delete(had, z.ID)
		}
		for id := range had {
			e.Forget(id)
		}
	case "play":
		entry := s.Entry
		if filepath.IsAbs(entry) {
			entry = filepath.Join(e.MediaDir(), filepath.Base(entry))
		}
		if err := e.Play(entry); err != nil {
			t.Fatal(err)
		}
	case "set":
		switch s.Name {
		case "paused":
			e.Paused = s.Value
		case "blackout":
			e.Blackout = s.Value
		case "handed_over":
			e.HandedOver = s.Value
		}
	default:
		t.Fatalf("unknown step %q", s.Op)
	}
}

func abs(n int) int { return max(n, -n) }

// off is how far two pictures are apart: the biggest difference, and how many values differ.
func off(a, b []byte) (most, n int) {
	if len(a) != len(b) {
		return 999, max(len(a), len(b))
	}
	for i := range a {
		if d := abs(int(a[i]) - int(b[i])); d > 0 {
			most, n = max(most, d), n+1
		}
	}
	return most, n
}

func TestParityShows(t *testing.T) {
	for _, show := range loadGolden(t).Shows {
		t.Run(show.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			os.Mkdir(filepath.Join(dir, "media"), 0o755)
			for name, data := range show.Files {
				if err := os.WriteFile(filepath.Join(dir, "media", name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg := must(t, show.Config)
			if got := asJSON(t, cfg).(map[string]any); !reflect.DeepEqual(got, show.Normal) {
				for k, v := range show.Normal {
					if !reflect.DeepEqual(got[k], v) {
						t.Errorf("settings %s: Go %v\nPython %v", k, got[k], v)
					}
				}
			}
			net := &recorder{}
			e := New(cfg, dir, net)
			defer e.Close()
			e.everyFrame = true
			now := 1000.0
			clock := func() float64 { return now }
			e.Clock, e.Mono, e.Tracker.Clock = clock, clock, clock
			if show.Venue != nil {
				e.Venue = VenueMaps(show.Venue, cfg.Zones)
			}
			values, differ := 0, 0
			for n, tick := range show.Ticks {
				for _, s := range tick.Do {
					do(t, e, s)
				}
				now += tick.DT
				net.sent = nil
				e.Tick(tick.DT)
				if p := e.Problem(); p != "" {
					t.Fatalf("tick %d: %s", n, p)
				}
				if tick.Grids == nil {
					continue
				}
				for i, want := range tick.Grids {
					if want == nil {
						continue
					}
					z := &cfg.Zones[i]
					most, k := off(e.ZoneGrid(z.ID).Pix, want)
					values, differ = values+len(want), differ+k
					if most > 1 {
						look, _ := json.Marshal(z.Look)
						var where []int
						for v, a := range e.ZoneGrid(z.ID).Pix {
							if abs(int(a)-int(want[v])) > 1 {
								where = append(where, v/3)
							}
						}
						t.Log("lights", slices.Compact(where))
						if fd := e.state(z.ID).fade; fd != nil {
							from, _ := json.Marshal(fd.from)
							t.Logf("fading %v of %v from %s", fd.t, fd.dur, from)
						}
						t.Fatalf("tick %d zone %s: off by up to %d on %d of %d values\nlook %s\nGo     %v\nPython %v",
							n, z.ID, most, k, len(want), look, e.ZoneGrid(z.ID).Pix[:min(48, len(want))], want[:min(48, len(want))])
					}
				}
				want := map[place][]byte{}
				for _, s := range tick.Sent {
					data, _ := base64.StdEncoding.DecodeString(s[2].(string))
					want[place{s[0].(string), int(s[1].(float64))}] = data
				}
				if len(net.sent) != len(want) {
					t.Fatalf("tick %d: sent %d universes, Python %d", n, len(net.sent), len(want))
				}
				for _, s := range net.sent {
					// one level in the picture is at most three on the way out (gamma 2.2 near full)
					if most, _ := off(s.data, want[s.place]); most > 3 {
						t.Fatalf("tick %d %v: channels off by %d\nGo     %v\nPython %v", n, s.place, most, s.data, want[s.place])
					}
				}
			}
			if float64(differ) > 0.1*float64(values) {
				t.Errorf("%d of %d values are one level off", differ, values)
			}
		})
	}
}

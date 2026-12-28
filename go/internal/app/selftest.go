package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/engine"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/patterns"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/web"
)

type counter struct {
	frames, lit int
}

func (c *counter) Send(_ string, _ int, data []byte) {
	c.frames++
	for _, v := range data {
		if v > 0 {
			c.lit++
			return
		}
	}
}
func (*counter) End() {}

// SelfTest draws every pattern on the array and on a row of colour lights. An update runs it on the new version before
// putting it in place, while the old one plays: it opens no ports, sends nothing and leaves no files.
func SelfTest() error {
	dir, err := os.MkdirTemp("", "xi-selftest")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	raw := `{"config_version": 2, "zones": [
		{"id": "a", "name": "Array", "ip": "127.0.0.1", "subnet": 3, "rows": 12, "cols": 35, "layout": "L", "row_per_universe": true, "enabled": true},
		{"id": "b", "name": "Bars", "area": "Stage", "ip": "127.0.0.1", "rows": 1, "cols": 8, "layout": "RGBW", "enabled": true}]}`
	var in any
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return err
	}
	cfg, err := config.Parse(in)
	if err != nil {
		return err
	}
	out := &counter{}
	e := engine.New(cfg, dir, out)
	defer e.Close()
	for _, k := range patterns.All {
		if err := e.PlayNamed("pattern:" + k.Name); err != nil {
			return err
		}
		e.SetLook(&cfg.Zones[1], config.ParseLook(map[string]any{"mode": "pattern", "pattern": k.Name, "color": "#ff8000"}), 0, nil)
		*out = counter{}
		for range 90 {
			e.Tick(1.0 / 30)
		}
		if p := e.Problem(); p != "" {
			return errors.New(p)
		}
		if out.frames != 90*13 || out.lit == 0 {
			return fmt.Errorf("%s: %d universes sent, %d with light", k.Name, out.frames, out.lit)
		}
	}
	if web.Client(0).Transport == nil {
		return errors.New("no certificates")
	}
	fmt.Println("selftest ok:", len(patterns.All), "patterns")
	return nil
}

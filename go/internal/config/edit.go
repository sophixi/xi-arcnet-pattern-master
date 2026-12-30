package config

import "regexp"

var zoneID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// UsableZoneID is an id XI Booking may give a new zone.
func UsableZoneID(id string) bool { return zoneID.MatchString(id) }

// UsableIP is a full IPv4 address.
func UsableIP(s string) bool { return usableIP(s) }

// Setup is what Boxes & zones on XI Booking shows and changes about a zone (its src/lib/lighting-zones.ts).
func (z *Zone) Setup() map[string]any {
	return map[string]any{
		"name": z.Name, "area": z.Area, "enabled": z.Enabled, "ip": z.IP, "net": z.Net, "subnet": z.Subnet,
		"universe": z.Universe, "start_channel": z.StartChannel, "cols": z.Cols, "rows": z.Rows, "layout": z.Layout,
		"row_per_universe": z.RowPerUniverse, "serpentine": z.Serpentine, "flip_x": z.FlipX, "flip_y": z.FlipY,
		"brightness": z.Brightness, "region": []any{z.Region[0], z.Region[1], z.Region[2], z.Region[3]},
	}
}

// WithSetup is the zone with those fields changed; anything else in fields is ignored.
func (z *Zone) WithSetup(change map[string]any) (Zone, error) {
	f := z.Setup()
	for k, v := range change {
		if _, ok := f[k]; ok {
			f[k] = v
		}
	}
	f["id"] = z.ID
	out, err := ParseZone(f)
	out.Look, out.Channels, out.Map, out.Spots, out.Dead, out.Source = z.Look, z.Channels, z.Map, z.Spots, z.Dead, z.Source
	return out, err
}

// Settings is the program's own settings that Boxes & zones shows and changes.
func (c *Config) Settings() map[string]any {
	return map[string]any{
		"bind_ip": c.BindIP, "fps": c.FPS, "art_sync": c.ArtSync, "brightness": c.Brightness, "contrast": c.Contrast, "grayscale": c.Grayscale,
		"hue": c.Hue, "tint": c.Tint, "gamma": c.Gamma, "pattern_speed": c.PatternSpeed, "pattern_scale": c.PatternScale,
		"pan_speed": c.PanSpeed, "pan_dir": c.PanDir, "fit": c.Fit, "canvas_w": c.CanvasW, "canvas_h": c.CanvasH,
		"beat_motion": c.BeatMotion, "beat_nudge_ms": c.BeatNudgeMS, "start_with_windows": c.StartWithWindows,
		"auto_update": c.AutoUpdate, "update_hour": c.UpdateHour,
	}
}

// ChangeSettings changes those settings; anything else in change is ignored. When one can't be used, none is.
func (c *Config) ChangeSettings(change map[string]any) error {
	f := c.Settings()
	for k, v := range change {
		if _, ok := f[k]; ok {
			f[k] = v
		}
	}
	f["config_version"], f["zones"] = 2, []any{}
	n, err := Parse(f)
	if err != nil {
		return err
	}
	c.ArtSync = n.ArtSync
	c.BindIP, c.FPS, c.Brightness, c.Contrast, c.Grayscale = n.BindIP, n.FPS, n.Brightness, n.Contrast, n.Grayscale
	c.Hue, c.Tint, c.Gamma, c.PatternSpeed, c.PatternScale = n.Hue, n.Tint, n.Gamma, n.PatternSpeed, n.PatternScale
	c.PanSpeed, c.PanDir, c.Fit, c.CanvasW, c.CanvasH = n.PanSpeed, n.PanDir, n.Fit, n.CanvasW, n.CanvasH
	c.BeatMotion, c.BeatNudgeMS, c.StartWithWindows = n.BeatMotion, n.BeatNudgeMS, n.StartWithWindows
	c.AutoUpdate, c.UpdateHour = n.AutoUpdate, n.UpdateHour
	return nil
}

// Plain is the look for every light, all the time: no timeline and no single lights.
func (l Look) Plain() Look {
	l.Picks, l.LightLevels, l.Pos, l.SpotOf, l.Steps, l.Cycle, l.MoveTime = nil, nil, nil, nil, nil, 0, 0
	return l
}

// Flashes is a look that can trouble people sensitive to flashing light (the same rule as XI Booking's
// src/lib/lighting.ts isStrobe).
func (l *Look) Flashes() bool {
	for i := range l.Picks {
		if l.Picks[i].Look.Flashes() {
			return true
		}
	}
	if len(l.Steps) > 0 {
		for i := range l.Steps {
			if l.Steps[i].Look.Flashes() {
				return true
			}
		}
		return false
	}
	if l.Beam["strobe"] > 0 && l.Mode != "off" && l.Level > 0 {
		return true
	}
	if l.Mode != "pattern" || l.Level == 0 {
		return false
	}
	switch l.Pattern {
	case "Static", "Lightning", "Stabs":
		return true
	case "Sparkle", "Scanner", "Theater Chase", "Heartbeat", "Bar Chase", "Call and Answer":
		return l.Speed >= 2
	}
	return false
}

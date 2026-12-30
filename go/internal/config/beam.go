package config

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// SweepSplit is a sweep where every head takes one of the spots and stays there.
const SweepSplit = 3

const maxSlots = 64

// What a look can do with a light's beam, by name (the same lists as XI Booking's src/lib/lighting-beam.ts).
var (
	beamRanges = []string{"strobe", "zoom", "focus", "iris", "spin"} // 0-1
	beamSlots  = []string{"gobo", "prism", "prism2", "frost"}        // which one, from 0
)

// Beam is what a channel does beyond holding its value. A range runs From..To; a wheel or a gobo has Slots.
// Colors go with a colour wheel's slots.
type Beam struct {
	Kind   string   `json:"kind"`
	From   int      `json:"from"`
	To     int      `json:"to"`
	Slots  []int    `json:"slots,omitempty"`
	Colors []string `json:"colors,omitempty"`
}

func parseBeam(v any) *Beam {
	f := asFields(v)
	b := &Beam{Kind: text(f["kind"])}
	value := func(v any) (int, bool) {
		n, ok := number(v)
		return whole(n, 0, 255), ok
	}
	if slices.Contains(beamRanges, b.Kind) {
		var ok1, ok2 bool
		b.From, ok1 = value(f["from"])
		b.To, ok2 = value(f["to"])
		if !ok1 || !ok2 {
			return nil
		}
		return b
	}
	wheel := b.Kind == "wheel"
	if !wheel && !slices.Contains(beamSlots, b.Kind) {
		return nil
	}
	list, colors := asList(f["slots"]), asList(f["colors"])
	for i, s := range list[:min(len(list), maxSlots)] {
		n, ok := value(s)
		if !ok {
			return nil
		}
		b.Slots = append(b.Slots, n)
		if wheel {
			c := "#ffffff"
			if i < len(colors) {
				c = color(colors[i], c)
			}
			b.Colors = append(b.Colors, c)
		}
	}
	if len(b.Slots) == 0 {
		return nil
	}
	return b
}

// readBeam is a look's beam settings. Anything missing rests at the channel's own value.
func readBeam(v any) map[string]float64 {
	f, out := asFields(v), map[string]float64{}
	for _, k := range beamRanges {
		if n, ok := number(f[k]); ok {
			out[k] = clamp(n, 0, 1)
		}
	}
	for _, k := range beamSlots {
		if n, ok := number(f[k]); ok {
			out[k] = float64(whole(n, 0, maxSlots-1))
		}
	}
	// off is the same as not set, except for the ones with a place of their own
	maps.DeleteFunc(out, func(k string, n float64) bool { return n == 0 && k != "zoom" && k != "focus" && k != "iris" })
	if len(out) == 0 {
		return nil
	}
	return out
}

// readAims is the heads a look points one by one: by hand, or at a spot.
func readAims(out *Look, f fields) {
	if n, ok := number(f["moveTime"]); ok {
		out.MoveTime = clamp(n, 0, 10)
	}
	light := func(k string) (int, bool) {
		i, err := strconv.Atoi(strings.TrimSpace(k))
		return i, err == nil && i >= 0 && i < maxLights
	}
	for k, v := range asFields(f["spotOf"]) {
		if i, ok := light(k); ok {
			if name := cut(strings.TrimSpace(text(v)), 30); name != "" {
				if out.SpotOf == nil {
					out.SpotOf = map[int]string{}
				}
				out.SpotOf[i] = name
			}
		}
	}
	for k, v := range asFields(f["pos"]) {
		i, ok := light(k)
		at, fine := pair(v)
		if !ok || !fine {
			continue
		}
		if out.Pos == nil {
			out.Pos = map[int][2]float64{}
		}
		out.Pos[i] = [2]float64{clamp(at[0], 0, 1), clamp(at[1], 0, 1)}
		delete(out.SpotOf, i)
	}
	if len(out.SpotOf) == 0 {
		out.SpotOf = nil
	}
}

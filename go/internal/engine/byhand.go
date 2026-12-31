package engine

import "github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"

// Lights that never come on by themselves (Sophi, Dec 30: "it's OK if they're added to scenes and somebody triggers them,
// just don't turn them on automatically"). A zone that's ByHand is dark until a person plays a scene or picks a look for
// it. A schedule, Autopilot, a playlist, a song's show and a restart don't count, and turn it dark again. Until the first
// time a person uses it, its box isn't sent anything for it at all, blackouts included.

// ByPerson has a person start these zones, or with none all of them.
func (e *Engine) ByPerson(ids ...string) {
	if e.lit == nil {
		e.lit = map[string]bool{}
	}
	for i := range e.Cfg.Zones {
		if z := &e.Cfg.Zones[i]; z.ByHand && len(ids) == 0 {
			e.lit[z.ID] = true
		}
	}
	for _, id := range ids {
		e.lit[id] = true
	}
}

// ByItself is something that wasn't a person's doing taking the lights over, except for the zones someone has set by hand.
func (e *Engine) ByItself(keep map[string]bool) {
	for id := range e.lit {
		if !keep[id] {
			delete(e.lit, id)
		}
	}
}

// waits says whether a zone is dark because nobody has started it.
func (e *Engine) waits(z *config.Zone) bool { return z.ByHand && !e.lit[z.ID] }

// silent says whether nothing at all goes out for a zone: nobody has used it since the program started.
func (e *Engine) silent(z *config.Zone) bool { return z.ByHand && !e.used[z.ID] }

// wake notes the zones a person is using this frame: playing, tested, aimed, flashed or with a lamp command.
func (e *Engine) wake() {
	for i := range e.Cfg.Zones {
		z := &e.Cfg.Zones[i]
		if !z.ByHand || e.used[z.ID] {
			continue
		}
		flashed := false
		if e.Flash != nil && e.Mono() < e.Flash.Until {
			_, flashed = e.Flash.Zones[z.ID]
		}
		cmd, lamp := e.Lamps[z.ID]
		if e.lit[z.ID] || flashed || lamp && e.Mono()-cmd.Start < lampHold ||
			e.Test != nil && e.Test.Zone == z.ID && e.Clock() < e.Test.Until ||
			e.Aim != nil && e.Aim.Zone == z.ID && e.Clock() < e.Aim.Until {
			if e.used == nil {
				e.used = map[string]bool{}
			}
			e.used[z.ID] = true
		}
	}
}

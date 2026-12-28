# XI Pattern Master in Go

The lighting PC's app, rewritten to run many more zones and to need nothing done at the PC. **Not on the venue PC yet:** the Python app in the folder above still runs the lights.

## Stages

1. **Engine (done):** patterns, colours, zones, fades, scenes, timelines, single lights, venue-wide patterns, Beat sync, Autopilot, Flash, tests, the aim pad, and Art-Net out. Reads the Python app's `xi_config.json` and never writes it.
2. **XI Booking link:** pairing, sync, instant updates (Pusher), Boxes & zones edits, box health, Find boxes, the live channel view.
3. **Service:** starts with the PC, restarts itself, updates only when no show is on, goes back to the last good version by itself, the local backup page, an installer.
4. **Try-out** on the venue PC, then the switch. Python stays installed as the fallback.

## Where things are

| Folder | What |
|---|---|
| `cmd/xi-lighting` | The program. Without `-send` it works everything out and sends nothing. |
| `internal/engine` | `Tick(dt)`: draws every zone (on all processor cores) and sends it. `engine.go` time, looks and scenes; `draw.go` zones; `layout.go` where lights hang; `output.go` channel values; `source.go` pictures and video. |
| `internal/patterns` | The 58 patterns and the colours. |
| `internal/config` | The settings file, checked field by field. |
| `internal/beat` | The DJ booth's beat. |
| `internal/img`, `internal/rng` | The parts of OpenCV and numpy the Python app uses, giving the same numbers. |

Video is played by `ffmpeg` (next to the program, or installed), in its own process. The installer will bring it.

## Checking it against the Python app

`go test ./...` replays `internal/engine/testdata/golden.json.gz`: every pattern on every kind of zone, and 12 random shows (fades, scenes, Autopilot, Beat sync, blackout, zones changed mid-show...), as the Python app played them. A light may be one level of 255 off (rounding).

After changing the Python app:

```
python go/internal/engine/testdata/golden.py . go/internal/engine/testdata/golden.json.gz
python go/internal/engine/testdata/golden.py . /tmp/many.json.gz 50 anyword      # 50 other random shows
cd go && go test ./... && XI_GOLDEN=/tmp/many.json.gz go test ./internal/engine -run Parity
```

The recording in git was made Dec 27 from main plus two branches that weren't merged yet: `claude/project-thread-71uo4i` (ccb0fea: venue-wide patterns, timelines, single lights) and `claude/project-thread-czzm3q` (aa4e749: wall patterns as the main picture, low and high brightness). Recording again needs both.

Different on purpose: the Python app's test mode for its own window isn't here; a paused show really stops (in Python, patterns in Beat sync's areas keep moving); the main picture isn't drawn when no zone shows it.

## Speed

Drawing one frame on one core of the same 4-core test machine (Dec 27), the array plus zones of 16 colour lights, each with a different pattern. There are 16.7 ms for a frame at 60 a second.

| Extra zones | Python | Go, one core | Go, four cores |
|---|---|---|---|
| 60 | 8.3 ms | 1.2 ms | 0.9 ms |
| 120 | 15.6 ms | 1.6 ms | 1.0 ms |
| 500 | 63 ms | 4.3 ms | 1.7 ms |
| 1000 | not measured | 8.0 ms | 2.7 ms |

`GOMAXPROCS=1 go test ./internal/engine -run xxx -bench Frame` measures it again.

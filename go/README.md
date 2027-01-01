# XI Pattern Master in Go

The lighting PC's app, rewritten to run many more zones and to need nothing done at the PC. It has run the venue's lights since Dec 28; the Python app in the folder above is the fallback.

## Stages

1. **Engine (done):** patterns, colours, zones, fades, scenes, timelines, single lights, venue-wide patterns, Beat sync, Autopilot, Flash, tests, the aim pad, and Art-Net out.
2. **XI Booking link (done):** pairing, sync, instant updates (Pusher), Boxes & zones edits, box health, Find boxes, the live channel view, the local backup page, and stepping aside for a console.
3. **Service (done):** starts with the PC, restarts itself, updates when nothing is going on, goes back to the last good version by itself, an installer.
4. **Try-out (Dec 28):** installed on the venue PC, together with XI Booking's new Lighting section.
5. **Song light shows (done, not tried with real CDJs or on the lights):** see below.

## On the PC

- **Installing:** unzip `XI-Lighting-Setup.zip` (release `xi-lighting`) and open **Install XI Lighting.exe**. It takes the Python app's settings, key and media with it, closes that app and takes it off the start-up list. Windows asks for permission once.
- **Going back:** open the old XI Pattern Master. While it's open this one sends nothing. It also puts itself back on the start-up list.
- **How it's doing:** the **XI Lighting** shortcut on the desktop, `http://127.0.0.1:8786` (only on the PC itself). The code to connect to XI Booking shows there.
- Everything is in `C:\ProgramData\XI Lighting`: `xi_config.json`, `media`, `lighting.log`, `versions`. The Windows service `XILighting` runs as LocalService.
- The service is the **keeper** (`internal/keeper`): it runs `xi-lighting run` as a program of its own and starts it again when it stops or is silent for 15 s. A new version is on trial for 10 minutes; if it stops twice in that time the one before comes back and the bad one is never installed again. Updates never replace the keeper: to change that, run the installer again.
- **Updates:** `go-release.yml` publishes every push to main that touches `go/`. The PC looks at `update_hour` and when asked from XI Booking, checks the file against GitHub's checksum, has it test itself, and waits while `Link.Busy` gives a reason: a show (`showUntil` in the sync), music heard, a cue within 15 minutes, a test. The lights hold their look meanwhile.

### What the log says

`lighting.log` has a line when something becomes different, never the same line over and over (package `changes`): XI Booking out of reach and back, instant updates lost, a light box that stops or starts answering, a console taking the stage, boxes nothing gets through to, the PC's clock being wrong, too few frames a second, pictures and song shows that can't be fetched, scheduled scenes that start or are skipped, updates, and changes XI Booking wouldn't take. No keys, codes or names of people.

The worst one also goes to XI Booking as `problem` in the status report, which keeps a history of it: the old app being open, settings that can't be saved, a box nothing gets through to for 3 seconds, a picture or pattern that fails (for a minute after the last time), and for 5 minutes a program that stopped by itself (the keeper passes on why).

## Consoles

Two senders on one box make the lights flicker, so while a console is on the lighting network nothing is sent to the stage's boxes (`internal/boxes/console.go`, `internal/link/console.go`; Sophi, Dec 28). A box is the stage's when a zone on it is in an area named like XI Booking's `stagePart`. The array and the rest carry on.

| Sign | Seen | Leaves |
|---|---|---|
| It asks for boxes (ArtPoll), or answers us as a controller, or broadcasts light data | at once, at the latest at our next question (10 s) | 25 s of silence |
| Only a stage box reports two senders (a console with discovery off that sends straight to the box) | after about 5 to 15 s, with flicker till then | **can't be seen**: someone says so (consoleGone, or the button on either page) |

A phone app that looks for Art-Net boxes counts as a console too: it can't be told apart. sACN consoles only show in the second way. Not tried with a real console yet. Hand over in XI Booking still stops everything until Take back, and wins.

## Song light shows

XI Library writes the shows and sends them to XI Booking, which keeps them (its `src/lib/lighting-songs.ts` has the format). They're on or off with the **Light shows** switch on XI Booking's Lighting → Play (`songs.on`). This PC keeps a copy of all of them in `songs`, so they play without internet. A show takes over the areas it has a lane for; the scene carries on underneath and comes back after it. Zones in `songs.stayOut` take no part. What shows at a beat is worked out from the beat alone (`internal/song`, `internal/engine/song.go`).

- **By hand:** `songs.play` in the sync {id, songId, beat, sinceMs, bpm}: that beat was that long ago, at that tempo (0 = the song's own). A new `id` for every start and every correction. Wins over the players.
- **By the players** (`songs.on`): the track's id on its stick, looked up in XI Booking's list of sticks. The song that leads is the one on air, then the tempo master, then the one followed so far. It isn't used when its tempo is more than 3% from the show's.
- **Which id:** a CDJ-3000X says the id from the stick's newer library (`plusId`), the others `trackId`. The two counts overlap, so never try one after the other.
- The report has `songs` {songId, byHand, deck, missing, problem, players: [{deck, model, firmware}]}.

Players only say what they play to devices on their own network, so `internal/beat/booth.go` joins it as "XI lights", number 7 to 15. It never controls a player. It joins only:

- while songs are on in XI Booking, and
- when a CDJ-900, 2000 or 3000, an XDJ-1000 or an XDJ-XZ is there. **Never with an XDJ-RX or RX2 on the network** (10 minutes of silence after one was heard): Beat Link's makers have reports of both crashing when a program joins. The venue has an RX2. Until it joins it sends nothing at all.

AlphaTheta has started to encrypt the players' network. An updated CDJ-3000X may ask on its screen about an "Unencrypted connection" when this PC joins, so turn songs on before the doors, not in the middle of a set. Whether an updated player still says what it plays in a readable way isn't known; `problem` says when one doesn't. The beats for Beat sync may be affected too.

`internal/engine/song_test.go` checks the lights against XI Booking's preview; `testdata/song-parity.mts` says how to write its numbers again.

## Ableton

Beat sync, patterns, timelines and Autopilot follow a performer's Ableton Live the way they follow a CDJ (`internal/beat/ableton.go`; Sophi, Dec 28). It hears **Ableton Link**, which Traktor, Serato, djay and many phone apps speak too. Only here, not in Python.

- It listens on UDP 20808 (multicast 224.76.78.75) on every network port and asks one laptop of each session for the session's clock. It never joins, so it can't change a performer's tempo, and Live's Link number doesn't count it.
- **Start Stop Sync** on in Live: the lights follow while Live plays. Off: Link has a tempo but nobody knows whether anything plays, so the lights follow as long as the laptop is there.
- A CDJ and Ableton at once: whoever played first keeps the lights until they stop. A laptop without Start Stop Sync gives way to a CDJ. Ableton goes before a tapped tempo.
- The status report says deck 0 for Ableton.
- **The PC's firewall lets it in only after the installer has run again** (`openFirewall`; updates can't change that). The laptop must be on a network the PC is on, not the guest Wi-Fi.
- Checked against Ableton's own library (Python package LinkPython-extern) on one machine: within 0.2 ms, through tempo changes, start and stop. Not tried with Live itself or over Wi-Fi yet.

## Moving heads and beams

For XI Booking's Remote and Room spots (Dec 30). The PC says `remote` in `knows` when it has this. A look without these fields plays exactly as before.

- **A look** may carry `beam` (`strobe`, `zoom`, `focus`, `iris`, `spin` 0 to 1; `gobo`, `prism`, `prism2`, `frost` which one, from 0), `pos` (light number to pan and tilt, pointed by hand) and `spotOf` (light number to a saved spot's name, so aiming the spot again moves it). Single lights (`picks`) have a `beam` of their own. `sweep` 3 gives each head one of the look's spots, in turn.
- **A channel** may carry `beam`: a range (`kind`, `from`, `to`), a choice (`kind`, `slots`) or a colour wheel (`kind` "wheel", `slots`, `colors`). Its `job` stays `shutter` or `fixed`, so an older app keeps holding `value`. The wheel goes to the colour nearest the look's main one.
- A head pointed by hand glides for about 0.15 s, since the phone sends a few places a second. `moveTime` (seconds, up to 10) is how long heads take to any new place; a sweep keeps its own pace. A light being tested, aimed or flashed is open and white: no strobe, no gobo.
- **Flash** may carry `strobe` (0 to 1): the held lights strobe instead, where they can. **Aiming** may carry `solo`: only the light being aimed is lit in its zone, so you can see which one you're moving.
- **Only by hand** (Sophi, Dec 30: movers may be in scenes, "just don't turn them on automatically"; `byhand` in `knows`; `internal/engine/byhand.go`): a group in the sync may carry `byHand`. Its lights stay dark until a person plays a scene or picks a look for them (`pressed`, a new id each time, sent for a minute; or a tap on the backup page). A schedule, Autopilot, a playlist or a restart turns them dark again, and a song's show leaves them out. Until a person first uses them after a start, nothing at all goes out for them, not even in a blackout, so the heads don't move either.
- **Motion** (Dec 31; `motion` in `knows`; `internal/engine/motion.go`): a look, or a single light's, may carry `motion` {kind, size, speed, spread, mirror, reverse}. The heads keep moving around wherever the look points them (a spot, a sweep, by hand). `config.MotionKinds` has the 30 shapes. Size 1 is 60° of pan and 45° of tilt each way; speed 1 is one round in 4 s at 120 BPM, and it follows a tapped tempo or the CDJs (without the push patterns get on a beat, which would make heads jerk). `spread` is how far apart the heads run along the shape, `mirror` turns the second half of them round. A change blends in over a second. Heads that are off, aimed or tested stand still. The dead zones go by the values that are sent, so they cover it: `TestMotionKeepsOutOfTheCrowd` runs every shape next to a crowd.
  - XI Booking's preview runs the same maths (its `src/lib/lighting-motion.ts`). After changing a shape, change both, run `go test ./internal/engine -run MotionShapes -write-motion <xi-booking-software>/src/lib/lighting-motion-parity.json`, then that repo's `lighting-motion.test.ts`.
- **Gradients on a colour wheel** (Dec 31): with a pattern of several colours each head takes the wheel's nearest to its own (`frame.ownColour`), unless the colours go by brightness or change faster than once a second.
- **More beam** (Dec 31): `beam` in a look may also have `shake` (0 to 1, the gobo it's on), `scroll` (0 to 1, all gobos going by) and `spinBack` (1 = the prism turns the other way). The channel says how: `shake` [[from, to] per slot] and `scroll` [from, to] on a gobo, `back` [from, to] on a spin.
- **Lamps** (Dec 30; `lamps` in `knows`; `internal/engine/lamp.go`): a channel may carry `lamp` {off, on}, the values that turn the light's lamp off and on (the SHEHDS mover's channel 15). The sync's `lamps` [{zone, id, on}] does each id once: the value is held 5 s, one light a second after another, through a blackout and in local mode too. Otherwise the channel stays at its own value, and Find and check never drives it.
- **Dead zones** (Dec 30; `deadzones` in `knows`; `internal/engine/dead.go`): a group may carry `dead`, for each light a list of zones, each the pan and tilt of its corners, marked on the floor. A head's light goes off whenever its beam may be in one: aimed there, passing through, or by the other pan and tilt that reach the same place. It's worked out from the channel values about to be sent, so scenes, the Remote, Flash, Test, songs and the backup page all go through it.
  - Heads don't say where they are. From the moment one is sent somewhere it counts as anywhere between the old and the new place, going at a slow pace (5 s for a whole turn, about 33 s when the light has a move speed channel held above 0), so the light can come back a moment after the head has arrived. After a start, a console or a gap it counts as anywhere at all.
  - A head that isn't marked for every zone stays dark, except while it's aimed or tested. Aiming with `mark` is lit everywhere: that's someone marking a zone. `pan` and `tilt` channels may carry `degrees`; without it 540 and 270.
  - 4° around a zone counts too, and so does the air above it up to head height. It covers this app only: not a console, not a head that was re-hung, not lights that can't move.
- Channels that turn a lamp off or reset a light never get a `beam`: XI Booking holds them.

## Where things are

| Folder | What |
|---|---|
| `cmd/xi-lighting` | The program and its commands (see `main.go`). `keep -quiet -root <folder>` runs it here: it works everything out and sends nothing. |
| `internal/changes` | Log lines only when something becomes different. |
| `internal/app` | One loop with everything in it, this PC's own page, updates. |
| `internal/link` | XI Booking: `apply.go` makes the lights match its state, `cues.go` cues and taps, `status.go` the report. |
| `internal/boxes` | Box health, Find boxes, consoles. |
| `internal/page` | The backup page for phones. |
| `internal/keeper`, `internal/update` | Keeping it running; new versions. |
| `internal/engine` | `Tick(dt)`: draws every zone (on all processor cores) and sends it. `engine.go` time, looks and scenes; `draw.go` zones; `layout.go` where lights hang; `output.go` channel values; `source.go` pictures and video. |
| `internal/patterns` | The 58 patterns and the colours. |
| `internal/config` | The settings file, checked field by field. |
| `internal/beat` | The DJ booth: its beat, what the players play, and a performer's Ableton. |
| `internal/song` | A song's light show: what's on at a beat. |
| `internal/img`, `internal/rng` | The parts of OpenCV and numpy the Python app uses, giving the same numbers. |

Video is played by `ffmpeg` in its own process. The installer brings it.

## Checking it against the Python app

`go test ./...` replays `internal/engine/testdata/golden.json.gz`: every pattern on every kind of zone, and 12 random shows (fades, scenes, Autopilot, Beat sync, blackout, zones changed mid-show...), as the Python app played them. A light may be one level of 255 off (rounding).

After changing the Python app:

```
python go/internal/engine/testdata/golden.py . go/internal/engine/testdata/golden.json.gz
python go/internal/engine/testdata/golden.py . /tmp/many.json.gz 50 anyword      # 50 other random shows
cd go && go test ./... && XI_GOLDEN=/tmp/many.json.gz go test ./internal/engine -run Parity
```

The connection has its own recording, `internal/link/testdata/golden_link.json.gz`: random evenings of syncs, taps, cues, zone edits, internet trouble and restarts.

```
python go/internal/link/testdata/golden_link.py . go/internal/link/testdata/golden_link.json.gz 8
python go/internal/link/testdata/golden_link.py . /tmp/many.json.gz 120 anyword
cd go && XI_GOLDEN=/tmp/many.json.gz go test ./internal/link -run Parity
```

The recordings in git were made Dec 27 from main plus two branches that weren't merged yet: `claude/project-thread-71uo4i` (ccb0fea: venue-wide patterns, timelines, single lights) and `claude/project-thread-czzm3q` (aa4e749: wall patterns as the main picture, low and high brightness). Recording again needs both.

Only here, not in Python: a **tapped tempo** (`tempo` in the sync, Dec 28). Patterns, colours and timelines run at its share of 120 BPM, except where Beat sync is following a CDJ that's heard. With no CDJ heard, Beat sync's areas pulse on it (`Tracker.Tap`, `Engine.pace`, `Link.applyTempo`).

Also only here: **playlists** (`playlist` in the sync, Dec 28): scenes one after another, each for some seconds or some beats. It is Autopilot with a length for every scene (`Autopilot.Stops`, `runPlaylist`). Seconds are counted in `Tick`; beats on the scene's own clock (`beatClock` from `sceneStart`), so a block ends where its timeline does, at any tempo. A new `run` starts at `from`; the same run with other blocks carries on in the block it's in. The saved state remembers the block (`keepBlock`), so a restart comes back to it, at its beginning. A cue or a scene tapped on the local page ends the playlist. **On the schedule** (Dec 29): a cue may carry a whole `playlist` (`Link.playList`), so it also starts with the internet down; its `run` is made from the cue's id on both sides, so the state that comes back after the report carries on instead of starting over. `sceneId` is its first scene, for older versions. A cue reported late goes as a `localChange` with `cue` in it. A running playlist does not hold back an update (`Link.Busy`): one that plays all week as background would mean no updates ever, and a show already holds them back.

Different on purpose: after a restart the main picture comes back (the Python app forgets it and shows Noise); the Python app's test mode for its own window isn't here; a paused show really stops (in Python, patterns in Beat sync's areas keep moving); the main picture isn't drawn when no zone shows it.

## What goes to the lights

- **Frame rate:** a DMX line carries at most 44 full frames a second, and the stage's DMXking box puts out 40 unless it's told otherwise. At 60 it drops every third frame, unevenly. **40** is the rate for DMX lights (`fps`, Boxes & zones). The setting stays as it was until someone changes it.
- **Sync** (`art_sync`, off at first): after each frame an ArtSync tells the boxes to put out every line together (`ArtNet.End`). Sent only at 40 or less, and only to Art-Net's own networks (2.x and 10.x), because it has to be broadcast. A box ignores it while a second program sends to it, and goes on by itself 4 s after the last one, so a console that takes over may wait that long. WLED ignores it. **Not tried on the venue's boxes**, and it isn't known whether the array's 16-port box understands it.
- **Dimming:** colours and dimmers are worked out in fractions (`engine/light.go`) and rounded once. In whole numbers a light at 20% had 8 steps left.
- **A light's own dimmer channel** shares the brightness with its colours, half each by the square root (`splitDimmer`): about 135 steps below 20%, and the colour holds. It used to be held at full. The light is the same if the lamp's dimmer is even (linear); a lamp with a curve of its own will look darker in the middle, so look at each kind of light once. A light with two dimmers for the same part keeps them at full, and so does a section's dimmer under a master.

Python has none of this. The comparison tests set `Engine.AsPython`, which rounds the old way and holds dimmers at full.

## Speed

Drawing one frame on one core of the same 4-core test machine (Dec 27), the array plus zones of 16 colour lights, each with a different pattern. There are 16.7 ms for a frame at 60 a second.

| Extra zones | Python | Go, one core | Go, four cores |
|---|---|---|---|
| 60 | 8.3 ms | 1.2 ms | 0.9 ms |
| 120 | 15.6 ms | 1.6 ms | 1.0 ms |
| 500 | 63 ms | 4.3 ms | 1.7 ms |
| 1000 | not measured | 8.0 ms | 2.7 ms |

`GOMAXPROCS=1 go test ./internal/engine -run xxx -bench Frame` measures it again.

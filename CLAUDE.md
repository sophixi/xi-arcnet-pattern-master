# XI Pattern Master: technical guide for Claude sessions

XI Pattern Master drives the pixel lighting array at XI, a Seattle nightclub, over **Art-Net**. It can also drive extra DMX fixtures, which it organizes as **zones**. Content can be looping video, panning images or built-in generative patterns, with a live preview. It is a Python/Tkinter desktop app. GitHub Actions ships it as a one-file Windows `.exe`, and the show PC runs that `.exe` **offline** except for a daily update check.

People: **Sophi** (owner, `sophixi` on GitHub) and **Ian**, who builds and patches the array. Ian tests on the real hardware.

## The hardware (main array)

| | |
|---|---|
| Node | Art-Net, IP **2.0.0.200**, mask 255.0.0.0 (show PC uses e.g. 2.0.0.10) |
| Addressing | Net 0, **Sub-Net 3**, Universes **0–11** → 15-bit port addresses 48–59 |
| Layout | **12 rows × 35 bulbs**, one universe per row, channels 1–35 |
| Bulbs | **White-only LED bulbs**, 1 channel each (`L`, 0–255), no color |

Extra zones: 7 areas of RGB pars and similar are being wired (Dec 2026; one Art-Net box per area at 2.0.0.101–107, universes 0:0:0–0:0:13; crew wiring guide linked from the XI Booking project doc claude/spec-lighting-zones.md). The default config includes a disabled example zone.

## Files

| File | Role |
|---|---|
| `xi_core.py` | Engine. Config schema and normalization, sources (video, pan image, pattern), zone sampling, pixel encoding, Art-Net sender, `Engine.tick()`. Has no GUI imports. `python xi_core.py --headless` runs it without a window. |
| `xi_patterns.py` | Built-in grayscale patterns (`PATTERNS` dict: name → class). |
| `xi_beat.py` | Beat sync: Pro DJ Link beat listener, deck following, the pulse curve. |
| `xi_pattern_master.py` | Tkinter app: the Play / Adjust / Zones / Settings tabs, preview drawing, scheduler and update UI. `--selftest` runs a non-GUI check. |
| `xi_update.py` | Self-updater (GitHub release check, download, verify, swap). |
| `xi_version.py` | `BUILD_SHA` / `BUILD_DATE`. Set to `"dev"` in git; **CI overwrites it** at build time. |
| `ci_test_update_swap.py` | CI-only test of the updater's batch-script exe swap on real Windows. |
| `.github/workflows/build-exe.yml` | Builds, self-tests and publishes the exe. |
| `xi_config.json` | Runtime settings, next to the exe or script. Git-ignored and auto-saved. |
| `media/` | The user's videos and images. Git-ignored except `.gitkeep`. |

## The Go version (`go/`, started Dec 27)

Sophi asked for the PC app in Go: a background service that starts with the PC, runs many zones, and needs nothing done at the PC. It's built beside the Python app, which stays the one on the venue PC (and the fallback) until Sophi says to switch. Status, stages and how to check it: `go/README.md`.

- **A Python change to patterns, looks, colours or output goes into Go too**, then record the Python app again and run the comparison (go/README.md). Until the switch, Python is right when they differ.
- `build-exe.yml` ignores `go/**`, `.md` files and the workflows: a push with only those doesn't publish an exe. To publish after changing only a workflow, start it by hand (Actions → Build Windows EXE).
- **Ableton** (Dec 28): the Go version also follows a performer's Ableton Live over Ableton Link (go/README.md, Ableton). The Python app doesn't.
- `go-release.yml` publishes the Go version to its own release, `xi-lighting`, on every push to main that touches `go/`. PCs with the Go version install it by themselves; the Python app never sees it.

## Frame pipeline (`Engine.tick(dt)`)

```
source.render(dt, cfg) ──► canvas (canvas_w × canvas_h BGR, default 350×120)
   │  grayscale (optional) applied to the rendered frame
   ▼
adjusted = look_lut[canvas]          # contrast around mid-grey, THEN brightness
   │                                  # brightness: 0 → black, 0.5 → unchanged, 1 → white
   ▼  for each enabled zone:
grid = sample_zone(adjusted, zone)   # crop zone.region (normalised x,y,w,h) → resize INTER_AREA
                                     # to zone rows×cols. Test mode: test_grid() instead.
grid = colorize(grid, hue, tint)     # ONLY if tint>0 and the layout has colour letters
grid *= zone.brightness              # per-zone trim
enc  = encode_pixels(grid, layout, gamma_lut)   # → rows×cols×len(layout) channel bytes
zone_patch(zone, enc) → (port_address, start_offset, bytes) writes
   ▼
merge into buffers[(ip, port_address)] = bytearray(512); send each universe once per frame
```

Key decisions:
- **Look (contrast and brightness) is applied to the canvas before sampling**, so the preview matches the output. Brightness comes after contrast, so its ends are absolute: at 0 every channel is 0, and at 1 every channel is 255, whatever the contrast.
- **The output LUT is gamma only** (`build_lut(gamma)`, default 2.2). Gamma maps 0→0 and 255→255.
- **Colorize never touches `L` zones.** If it did, tinting the white array would only dim it. Color zones get `HSV(hue, tint, V=luma)`.
- Packets carry only the used length, rounded up to an even number (Art-Net requires that). So the main array sends 36 bytes per universe.
- **Blackout** sends full **512-channel zero frames** to every universe of every zone, enabled or not. Quitting sends the blackout 3 times in case UDP drops a packet. The software output has been verified as all zeros. If bulbs still glow, suspect another Art-Net sender being merged by the node (Resolume), or LED ghosting on the dimmer/driver.

## Zones (`DEFAULT_ZONE`, `normalize_zone`)

Fields: `name, enabled, ip, net (0–127), subnet (0–15), universe (0–15), start_channel (1–512), cols, rows, layout, row_per_universe, serpentine, flip_x, flip_y, brightness, region [x,y,w,h]`.

- **Layout string:** one letter per DMX channel of a pixel or fixture. `L` = luma, `R G B W` = color (with `W` present, W = min(R,G,B) is subtracted from RGB), `A` = amber (approximated), `D` = fixed 255 (dimmer), `0` = fixed 0. Examples: `L`, `RGB`, `GRB`, `DRGB`, `RGBW`.
- **Port address** = `(net << 8) | (subnet << 4) | universe`. `fmt_port()` shows it as `net:sub:uni`.
- `row_per_universe=True`: row *r* goes to port address `base + r`, starting at `start_channel`. That's the main array.
- `row_per_universe=False` (packed): pixels run on in row order, and when the next pixel wouldn't fit in 512 channels, writing moves to the next universe at channel 1. A pixel never straddles two universes.
- Serpentine reverses odd rows. Flips are applied before serpentine.
- `zone_problems()` flags overflow past 512 or a bad IP. A zone with problems still previews but **isn't sent**.
- Several zones can write into the same universe (e.g. pars at channel 101 of the array's universe 0:3:0). Buffers are merged by `(ip, port)`.

## Looks, scenes and the XI Booking link (Dec 2026)

- Every zone has `id` (fixed, made on first load; duplicated ids are renewed), `area` and `look` (`normalize_look`: mode follow|solid|pattern|media|off, color, color2, level, pattern, speed, scale, media). **follow** is the old pipeline and the default, so old configs output exactly as before (`core_selftest` checks this). Other modes render per zone at the zone's own size in `Engine.render_look` (patterns per zone, slot "cur"/"old" during fades).
- `Engine.zone_output`: look → fade blend (`set_look(i, look, fade)`) → zone trim × `master_level` × `area_levels[area]`. Blackout still zeroes everything after.
- Dec 3: look mode **draw** (`pixels` = rows of 0–9 joined by "/", max 48×1200; `text` = the words it was made from). Speed 0 = still and centred, otherwise scrolls in from the right at `SCROLL_COLS_PER_SECOND` (8) × speed. Media looks with an image and speed 0 are a still picture fitted whole (`still_image`). XI Booking lists uploaded pictures in the sync payload (`media`: file, sha256, size); `xi_link` downloads missing ones from `/api/public/lighting/media?file=` into the media folder (SHA checked, `.part` then rename, 25 MB cap, retry after 60 s) and reports the folder's file names in its status.
- Scenes (`cfg["scenes"]`: id, name, fade, looks {zone id: look}, renter_ok); `apply_scene` only touches zones the scene names. `capture_scene` saves current looks.
- `NodeWatcher` binds UDP 6454 (SO_REUSEADDR), unicasts ArtPoll to each zone IP every 10 s, records ArtPollReply. Can't bind → health "unknown", output unaffected.
- `xi_link.Link` (runs its HTTP on one thread; `tick()` on the Tk thread every 250 ms): pairing via `/api/public/lighting/pair`, then `GET /api/public/lighting/device?v=` (Bearer key) and `POST` status / cueFired. XI Booking's payload (scenes, overrides, master, areaLevels, blackout, holdUntil, cues, claim) is applied only in remote mode and saved as `link_cache`. `go_local()` is called by every look/scene/dimmer/blackout change made in the UI. Cues fire when their time passes between two ticks (never ones before start-up). `link_selftest` covers it without a network.
- Dec 6: **light groups, aim spots, haze, switches, beat sync** (design doc linked from XI Booking's project doc claude/spec-lighting-zones.md).
  - XI Booking's sync carries `groups` (Lighting → Lights): `xi_link.apply_groups` makes one zone per group (`source: "booking"`, id `g<uuid>`, rows 1, cols = lights, `flip_x` = reversed chain), changes and removes them to match, and keeps each zone's look. Hand-made zones (the main array) are never touched. A payload without `groups` changes nothing (older XI Booking).
  - Such zones carry `channels` ([{job, value}], jobs in `CHANNEL_JOBS`, same list as XI Booking's src/lib/lighting-fixtures.ts) and `spots` ({name: [[pan, tilt] per light]}). `layout` is derived (R G B W A, L for dimmer/UV, 0 for the rest) so previews and colour checks work. `encode_jobs` drives each channel: colour mixed (white taken out when there's a white channel) with dimmer held at 255; no colour mix = brightness on the dimmer; pan/tilt 16-bit from `Engine.aims_for` (aim pad, else the look's spot, else a slow or very slow eased sweep between 2-4 spots, else Parked); haze/fan from `look.haze` 0-3; relays from `look.switch` (keep holds the last value); shutter, move speed and everything else at the profile's value.
  - **Lights with sections** (Dec 17: pixel bars, LED bars, multi-zone washes from the Open Fixture Library's matrix fixtures): a channel may carry `pixel` (section, from 1; 0 = whole light). `channel_sections(channels)` = the most sections; `apply_groups` makes the zone `count × sections` pixels wide, and `zone_lights(z)` gives the light count back (aims, Test, the 512 check and `zone_universes` count lights). `encode_jobs` reshapes the grid to lights × sections: a section channel uses its own pixel, a whole-light channel (master dimmer, strobe) the light's average. Self-test: two 8-section RGBA bars byte by byte. XI Booking's converter is `convertLibraryFixture` in src/lib/lighting-library.ts.
  - Look fields added: `aim`, `sweep`, `haze`, `switch` (keep `normalize_look` and XI Booking's `normalizeLook` in step).
  - **Find and check** (Dec 17, for the cabling week): the sync's `test` may carry `light` (0-based, counted left to right as XI Booking lists them) and `channel`. `light` alone blinks that light (all its sections) white twice a second; `light` + `channel` sends every channel of the group at 0 except that one at 255 (`Engine.channel_check_for`, applied after `encode_jobs`, before `zone_patch` flips a reversed chain). Each step is a new `id`.
  - **Box report**: the status sends `boxes` [{ip, health, name, outputs, merging}] from the ArtPollReplies (`NodeWatcher.box_report`, `parse_artpoll_outputs`: NetSwitch/SubSwitch/SwOut of each output port). XI Booking's Lights page shows it per area and warns when a box's output universe doesn't match its lights (the usual dark-run mistake with the single-universe Pknight CR011R boxes).
  - Lights → Test (`test` in the sync) and the aim pad (`aiming`) work in local mode too: `Engine.remote_test` lights each light white for 0.6 s in turn then all; `remote_aim` points heads (one or all) lit white.
  - **Beat sync** (`xi_beat.py`): listens on UDP 50001 for CDJ beat packets (Beat Link's layout), follows the first player that plays until it's silent 2 s, ignores the mixer (device > 16). `beat` in the sync (and a scene's `beat`, applied with the scene, cues too) = {on, low, high, bar, areas}. `Engine.zone_output` multiplies each zone in those areas by `beat_level` after the dimmers: Highest on the beat, eased fade to Lowest over 70% of the beat (or bar), Highest when nothing heard for 4 s. Settings → **Nudge (ms)** (`beat_nudge_ms`) shifts it. **Beat motion** (Dec 22): when **Beat sync is on** (XI Booking's switch or a scene, Sophi's call: no separate switch) and a CDJ is heard, patterns in Beat sync's areas (`Engine.in_beat`; the main playlist when a follow zone is in them) every built-in pattern (main playlist and pattern looks) steps on the beat clock instead of seconds: `BeatTracker.beats()` = beats heard + an eased push through the current beat, and `Engine.motion_dt` turns its change into time at `MOTION_REF_BPM` 120 (normal speed at 120 BPM, twice at 240). So patterns follow the tempo and surge on each beat. Beat sync off, no beat for 4 s, a jump, or the PC's override checkbox (`beat_motion`, Settings → Beat sync) off: plain `dt`, exactly as before. The status report sends `beat: {heard, bpm, deck}`. The PC's lighting port needs a second address 169.254.10.10/255.255.0.0 to hear CDJs that gave themselves 169.254 addresses; rekordbox can't run on this PC at the same time (port clash shows under Settings → Beat sync).
- Dec 18: **fast scene changes**.
  - `xi_push.py`: Pusher websocket (protocol 7, websocket-client). XI Booking's sync carries `push` {provider, key, cluster, channel}; the PC subscribes to `private-xi-lighting-<venue>` (auth via `/api/public/lighting/push-auth`, Bearer device key) and an event only wakes the HTTP worker (re-checks after 0.3 s for up to 3 s, in case the push beats the write). Backoff 1/2/5/10/30 s; the 10 s poll keeps running. Status reports `push: {connected, since}`.
  - After applying a new version the PC POSTs `{applied: {version, at}, sentAt}` on a second worker (`_fast_jobs`) so XI Booking can show "reached the lights in 0.3 s" (PC clock lined up with sentAt). `sceneFade` in the sync overrides the scene's fade (Snap = 0.3 s).
  - `xi_local.py`: local backup page on the PC's Wi-Fi address (`local_ip` in config, never 2.0.0.0/8), port 8787. Off until XI Booking sends `local` {salt, pinHash}; PIN checked as sha256(salt:pin), 5 wrong = 3 min lockout, 12 h HttpOnly SameSite=Strict cookie, POSTs need the X-XI header and JSON. Taps queue and are applied on the Tk thread (`link.apply_local`, link_tick every 50 ms); the PC posts `localChange` and holds off syncing until it's recorded (last change wins). Windows firewall must allow 8787 on the Wi-Fi network.
- Dec 25: **Find boxes** (XI Booking → Lighting → Lights). The sync's `findBoxes` {id} runs `NodeWatcher.start_scan` once per id, in any mode (`Link._run_scan`). It broadcasts ArtPoll to 2.255.255.255 and, from each of the PC's addresses, 255.255.255.255 (so boxes on factory addresses answer too), three times over `SCAN_SECONDS` 5, without blocking the lights. The next status report carries `scan` {id, at, error, onNetwork, boxes}. `parse_box` reads name, long name, outputs, RDM (Status1 bit 1) and MAC (two MACs on one IP = `shared`); other lighting programs' replies are skipped. No RDM discovery of the lights.
- Dec 27: **Boxes & zones** (zones and settings from a phone). The sync's `setup` {edits, boxes}: `Link.apply_zone_setup` makes each edit id once (remembered in config `setup_done`, last 300), in order, in local mode too, only the fields sent (`ZONE_SETUP_FIELDS`, `SETTINGS_FIELDS`), never on zones with source "booking". `boxes` are extra addresses to poll (`Engine.extra_ips`). The status carries `setupDone`, `settings`, `addresses`, and per zone `source` and `setup`; `boxes[].from` is the PC address used to reach each box (`address_to`; "" = no way there). `on_setup` refreshes the window's forms. A payload without `setup` changes nothing. `setup_selftest` covers it. Adding a zone field or setting? Add it to those lists and to XI Booking's src/lib/lighting-zones.ts.
- Dec 27: **Layouts** (XI Booking → Lighting → Lights → Layout). A group in the sync may carry `map` {rows, cols, xy}: the area's grid (at most `MAX_MAP_CELLS` 64 a side) and each pixel's place on it, 0 to 1. `normalize_map` checks it against the zone's pixel count (a bad one is dropped). `render_look` draws the pattern on that grid and `map_sample` takes the nearest cell for each pixel. Zones in one area with the same pattern, speed and scale share one picture a frame (`Engine.area_frames`), so a pattern runs across all of them. Fire and Equalizer rise from the bottom there (`Pattern.upright`). No `map`: exactly as before.
- Dec 28: **Bars and colours.** The layout `map` may also carry `bars`, `len` (lights along the longest bar), `at` ([bar, place along it] per pixel, always top to bottom or left to right, whichever way the bar hangs) and `gap` [across, down] (cells between neighbours). `Pattern.along` patterns draw one row per bar when `len` > 1; others use the area's grid. No such fields: as before.
  - Look fields `colors` (up to 4 more), `amounts`, `colorBy` (`COLOR_BY`), `colorEvery` (s; 0 = still, never under `MIN_COLOR_EVERY`), `colorBlend`; `color2` is the dark end. `low` and `high` (0 to 1, default 0 and 1; Dec 28) are the pattern's darkest and brightest: above 0 each light holds its own colour at `low` (or `color2` does, lifted to `low`, when it isn't black), before `level`, the zone's brightness and the dimmers. `xi_patterns.colour_lights` paints them. Clocks: `Engine.colour_clock`, and `beat_clock` in Beat sync's areas (0.5 s = one beat). Random choices use `hash01`, so XI Booking's preview gets the same ones.
  - Look fields `turn`, `mirror`, `reverse`, `offset` (`Engine.render_pattern`): mirroring swaps each light's place, bar and colour for the one it copies (`mirror_places`), then `turn_places` finds where it falls on a picture just big enough for the turned area. On bars, `along` patterns go one of four ways (`turn` to the nearest quarter): 0/180 along every bar, 90/270 from bar to bar (`bar_lines`, `Pattern.across`: one row, each cell a whole bar, slowed by `pace`); patterns with `turns = False` ignore it. Without bars they're drawn in `TURN_LANES` lines. `reverse` runs the clock backwards for patterns with `reverses = True`; `offset` is `Pattern.offset`.
  - **Wall patterns** (`WallPattern`, 12, Dec 28): worked out light by light from where each one hangs (`wall_places`: place across, real height, column of bars), so no grid. `turn` goes to 0 or 180 (`flip`). Zones of an area share the clock. On the array each column of bulbs counts as a bar; in a single line the middle is the top.
  - **XI Booking's preview runs the same maths** (`src/lib/lighting-preview.ts`, `lighting-colours.ts`). After changing a pattern or the colours: change both, run `python parity_samples.py ../xi-booking-software/src/lib/lighting-parity.json`, then that repo's `lighting-parity.test.ts`.
- Dec 27: beat sync tries its port again every 10 s when it can't open it, so it starts by itself once the other program lets go.
- Dec 28: **Timelines, single lights, venue-wide patterns, Flash, Autopilot, live channels, handing over** (XI Booking's new Lighting → Play). An older XI Booking sends none of it and nothing changes. `show_selftest` in xi_core.py and in xi_link.py cover it.
  - Look fields, left out when unused: `steps` [{look, loops}] with `cycle` (the scene's length in loops), `picks` [{lights, look}], `lightLevels` {light: 0-1}, `wide: true`. A look with steps is otherwise its first step, so an older app shows that. `one_look` strips all but `wide` (status reports, changes made in this window).
  - **Timelines:** a loop is `LOOP_BEATS` 8 beats, `LOOP_SECONDS` 4 on `beat_clock` (which follows the DJ's beat while Beat sync does, else runs at 120 BPM). `step_index(loops, at, cycle)` says which step is on; steps change with a hard cut. `Engine.started[zone]` is when it began. `set_look` with the same look never restarts one, nor does a change that leaves the loops as they were; zones that come back to the scene join at `scene_start`.
  - **Single lights:** `light_units(z)` = (lights, pixels each); grids like the main array have none. Order: step, base look, `picks`, `lightLevels` (`render_zone`). Sources of picks sit in slots "cur/0", "cur/1"...
  - **Venue-wide:** the payload's `venue` {rows, cols, bars, len 1, gap, zones: {id: {xy, at}}} becomes a layout per zone (`venue_maps`). `render_look` draws a `wide` pattern on it, one picture for everyone (`wide_src`, owned by no zone), mirrored by folding places (`fold_map`), on the beat when Beat sync is on at all. A zone that isn't on the venue draws its own.
  - **Flash** `flash` {zones: {id: lights or null}, secondsLeft}: full white × master, over everything but blackout. Ends by itself; never from a saved payload; not in local mode.
  - **Autopilot** `autopilot` {bpm, loops, scenes}: `autopilot_step`, counted on the CDJs' beat when heard (Beat sync needn't be on), else at bpm. Zones in `overrides` are left alone. A cue, a scene from the local page or a change in this window ends it. `status.sceneId` tells XI Booking which scene is on.
  - **Live channels** `watch` {ip, port, secondsLeft}: `keep_watch` copies what was sent 10 times a second; `Link._send_channels` POSTs `{channels: {ip, port, seq, frames: [base64]}}` twice a second, one at a time, on the fast thread.
  - **Handed over** `handedOver`: `Engine.tick` and `all_dark` send no Art-Net data at all, not even dark frames, in local mode and after a restart too. **Take the lights back** is on XI Booking, this window's Areas tab and the local page (`takeBack`), so it works without internet.
  - The **show lock** is XI Booking's alone: nothing to do here.
  - `status.knows` lists what this version can do (`KNOWS`), so XI Booking can ask for an update instead of trying. Up to `MAX_BOXES` 128 boxes.
  - parity_samples.py writes samples for venue-wide patterns, `step_index` and `autopilot_step` too.
- XI Booking side: docs/features/lighting.md in sophixi/xi-booking-software. Keep `normalize_look` and XI Booking's `src/lib/lighting.ts normalizeLook` and `PATTERNS` in step.

## Sources

- **VideoSource:** OpenCV FFmpeg backend with `CAP_PROP_HW_ACCELERATION = VIDEO_ACCELERATION_ANY` for **GPU decoding** (D3D11 on Windows), falling back to CPU. It plays at the file's own fps by accumulating `dt`. When several frames have to be skipped it `grab()`s them without decoding and only `retrieve()`s the last. The fitted frame (crop or stretch to the canvas) is cached until the frame changes. It loops at the end.
- **PanSource:** scales the image to the canvas height (or width, for up/down), tiles it, and scrolls by `pan_speed × span × dt` with wraparound.
- **PatternSource** (`xi_patterns.py`): every pattern returns float 0–1.
  - *Grid* patterns (`grid=True`: cascades, rain, scanner, sparkle, static, row wave) render at the **first enabled zone's rows × cols** and are scaled up with nearest-neighbor, so every bulb gets a crisp value.
  - *Smooth* patterns render at **4× bulb resolution** (e.g. 140×48), not the full canvas, then get upscaled with linear interpolation. Bulbs average 4×4 blocks, so the output is the same and the maths is about 6× cheaper.
  - Shared controls are `pattern_speed` (time multiplier) and `pattern_scale` (feature size).
  - Dec 16: 16 more (30 in all): Fire, Aurora, Lava Lamp, Spiral, Tunnel, Radar Sweep, Checkerboard, Heartbeat (smooth); Twinkle, Theater Chase, Snake, Wipe, Bounce, Equalizer, Fireflies, Lightning (per bulb). Each was checked on the 35×12 array and on a 1×8 par row (Bounce goes side to side, Equalizer becomes a level, Fire just flickers, Lava Lamp blobs are bigger on a single row) and for frame-to-frame flicker. Lightning flashes on purpose; XI Booking's `isStrobe` flags it, plus Theater Chase and Heartbeat at speed 2+.
  - Dec 22: **the array's 35 run bar to stage on the ceiling** (rows are not up/down). Fire and Equalizer on a wide zone of several rows now rise **along the length from both ends at once** (bar end and stage end, meeting in the middle) via `from_both_ends()`; Equalizer bars peak at 90% so the halves never join. Single rows and tall zones behave as before. Sophi asked for only these two to change; don't reorient other patterns.
  - To add a pattern: subclass `Pattern`, implement `render(h, w, scale)` (or `render(rows, cols, scale)` with `grid=True`), and add it to `PATTERNS`. It then appears in the playlist as `◆ Name`. The self-test renders every pattern, so a broken one fails CI.
- The playlist is all patterns first (entries are `pattern:<Name>`), then `scan_media(media_folder)`. `last_played` is saved in config and restored at startup, including after an auto-update restart.
- Test mode replaces sampling with `test_grid()`: each row lit dim with pixel 1 at full, then each column at full. It is not affected by the look settings.

## Timing and CPU

- The output loop is driven by `root.after` with a **fixed-rate, drift-free schedule** (`_next += 1/fps`). The fps can only be one of `FPS_OPTIONS = [12, 24, 30, 60, 120]` (`MAX_FPS = 120`), and other values snap to the nearest option. Actual fps is measured and shown.
- On Windows the app calls `winmm.timeBeginPeriod(1)` (`high_res_timer()`). Without it, Windows sleeps in roughly 15.6ms steps, which caps output near 64fps.
- The **preview** runs separately from output: at most 20fps, skipped while the window is minimized, and switched off entirely with the **Show preview** checkbox. Bulbs are drawn with vectorized OpenCV, using a cached anti-aliased disc mask × a nearest-neighbor upscale of the grid. Images reach Tk as PPM data.
- Measured on a 2-core Linux box at 60fps: Noise used 16% of a core with the preview on and 6% with it off. 1080p mp4v video used about 37% (CPU decode, since there's no GPU there).

## Config (`xi_config.json`)

`normalize_config()` clamps and validates every field, so treat it as the schema. Keys: `config_version (2), bind_ip, fps, brightness, contrast, hue, tint, gamma, pan_speed, pan_dir, fit, pattern_speed, pattern_scale, grayscale, canvas_w/h, media_folder, last_played, auto_update, update_hour, last_update_check, zones[]`.

**Migration:** a config with `config_version < 2` resets `brightness` to 0.5 and `fps` to 60. In version 1, brightness was a 0–1 dimmer.

Saving is debounced (600ms) and atomic (write to `.tmp`, then `os.replace`).

## Build, release and update

1. Every push to `main` runs `build-exe.yml` on `windows-latest` with Python 3.12 and `opencv-python-headless`. It:
   - stamps `xi_version.py` with the commit SHA,
   - runs `pyinstaller --onefile --windowed --name XIPatternMaster`,
   - runs `XIPatternMaster.exe --selftest` (renders every pattern, decodes a generated video, checks 12 universes are produced, checks the Tk runtime is bundled),
   - runs `ci_test_update_swap.py` (a real batch-script swap on Windows),
   - zips it as `XI-Pattern-Master-Windows.zip` with `XI Pattern Master.exe`, `media/` and `README.md`,
   - and replaces the GitHub release tagged **`latest`** (`target_commitish` = the SHA).
2. **The updater** (`xi_update.py` plus `App.update_tick`) checks every 30 seconds whether a daily check is due: `auto_update` is on, the local hour is ≥ `update_hour` (default **8**), and `last_update_check` isn't today. That catches up if the PC was off at 8am. A failed check (e.g. the PC is offline) retries every 30 minutes.
   - The check calls the public GitHub API with no login (`/releases/tags/latest`) and compares `target_commitish` with `BUILD_SHA`.
   - If they differ, it downloads the zip in a background thread, checks its size and SHA-256 against the ones GitHub lists for the release (`check_download`, Dec 26), extracts the exe and **runs `--selftest` on the new exe**. If that fails, nothing is installed.
   - If it passes, `install_and_restart()` writes `apply_update.bat` and quits the app (which blacks out and saves config). The script waits for both PIDs, because the one-file exe runs as a bootloader parent plus a child. It then copies the current exe to `XI Pattern Master.previous.exe`, copies the new one over it (retrying up to 30 times while the file is locked, then rolling back) and relaunches.
   - The script runs with `restart_env()`: without it the relaunched exe inherits PyInstaller's `_PYI_*` variables, looks for the old copy's deleted temporary folder and stops with "Failed to load Python DLL" (reproduced Dec 25 with a small one-file build, after the venue PC went quiet on an update). The copy that is installed does the relaunch, so a fix here only helps from the update after it.
   - Manual **Check for updates now** asks before installing. The scheduled check installs on its own.
   - **Check for update from XI Booking** (Dec 15): Lighting → Setup's button stores `lighting_state.update_check` {id, at}. The sync carries it as `updateCheck` for 24 h, and `xi_link` reads it in any mode (`Link.update_request`). `App.link_tick` runs `remote_update_check(id)` once per id: it saves `update_check_done` first, then runs the same unattended check as 8 AM. The status report sends `update: {checkId, message, at}`, so Setup shows "waiting for the PC", then whatever the updater said. All updater text goes through `App.set_update_status`.
   - Running from source (`BUILD_SHA == "dev"`) only reports that an update exists.
3. The repo is **public**, so release downloads and API calls need no login.

## Working on it

- **Linux test environment:** `/usr/bin/python3.12` has tkinter; install `opencv-python-headless numpy`. Run the GUI with `xvfb-run -a -s "-screen 0 1280x800x24" python3.12 xi_pattern_master.py`. Take screenshots with `import -window root out.png`.
- **Fake Art-Net receiver:** bind UDP `127.0.0.1:6454` and point a zone's IP at `127.0.0.1`. Packet layout: `"Art-Net\0"`, OpCode `0x5000` little-endian, ProtVer 14, Sequence, Physical, SubUni (low byte of port address), Net (high 7 bits), Length (big-endian), then data.
- **Before pushing,** always run `python xi_pattern_master.py --selftest` (it also runs `core_selftest` and `link_selftest`). CI rebuilds and republishes the exe on every push to `main`, and the scheduled updater installs it at 8am. **Anything pushed to main reaches the venue PC the next morning.**
- Commit as `sophixi <sophi@outland.club>`.
- Don't run Resolume Arena and this app against the same node at the same time. Both send to 2.0.0.200.

## Reliability rules (Dec 26 bug hunt)

- **Pattern clocks are `np.float64`** (`Pattern.t`). With a plain Python float numpy 2 works in 32 bits, and a pattern that had run for days stuttered: at three days Ripples, Tunnel and Row Wave froze on a third of the frames, then jumped two. A restart hid it, so testing from zero never showed it. Test long runs by stepping a pattern to 3 days first. Needs numpy 2 or newer.
- **Universes let go dark.** Boxes hold the last frame. When no zone uses a universe any more (removed, switched off, moved), `Engine.tick` sends it zeros `RELEASE_FRAMES` (3) times, then stops. A universe that got shorter keeps its old length.
- **Look changes keep moving** (`set_look`): the same pattern or words with other settings carry on where they were; the same video or picture keeps its one source and only its brightness fades. A missing media file is tried again every 3 s, not on every frame.
- **Reports to XI Booking** (`Link._reports`): a cue that fired and every tap on the local page wait in order until XI Booking has recorded them, and nothing it sends is applied until then. A cue that couldn't be reported at once goes as a `localChange` (scene) with its real time. Before this, a cue that fired while the internet was out was undone when it came back.
- **Cue time** (`cue_now`): XI Booking's clock (the Date of its answers) when this PC's is more than 5 s off; the status line says how far off. Waiting and retrying use `mono()`, never the wall clock.
- **Settings file:** each good start copies it to `xi_config.json.backup`; a damaged one is kept as `.damaged` and the backup is used. Importing a file that isn't ours changes nothing.
- **Nudge** moves the flash itself (`BeatTracker._place`), later or earlier.
- **Updates:** a failed download or self-test is tried 3 times that day, 30 minutes apart, then the next day.
- **Versions are pinned** in requirements.txt and the workflow. Pull requests run the self-test on Linux and Windows (`test.yml`); only a push to main builds and publishes.

## Troubleshooting flicker (Dec 15)

Reported: "lights are flickering and not smooth anymore". Findings:
- **Dec 26: a second cause was found, in the patterns after all**: they stuttered once the app had run for days (see Reliability rules). The check below started every pattern from zero, so it missed it.
- **The engine output and frame timing are the same as the smooth Dec 2 build.** I replayed all smooth patterns at a fixed 60fps and compared every DMX value frame by frame. Both builds gave identical values, with no up-down flicker events and a steady frame interval (sd about 0.5ms). Don't "fix" the pattern maths.
- **Most likely cause: two Art-Net senders** to 2.0.0.200, either Resolume or a second copy of this app. The node mixes them (HTP, or the latest packet wins), and the output flips between two pictures.
  - The app now has a **single-instance guard** (`single_instance()`: a Windows named mutex `Local\XIPatternMaster`, or a localhost port 47391 elsewhere). It's released when the process exits, so the updater's relaunch still works.
  - Box health now reads the **"merging" bit** (bit 3 of GoodOutputA) in the box's ArtPollReply (`parse_artpoll_merging`) and shows a red **TWO SENDERS** warning naming the universes.
- **Beat sync** (when a scene or XI Booking turns it on) jumps the whole array to Highest on every beat and fades it to Lowest by design, which reads as flicker. The status line now shows **BEAT SYNC (pulsing)** whenever it's on.
- If none of those apply: **hardware**. Suspect bad DMX cables between node outputs and dimmers (Ian was replacing broken ones), missing terminators, or cheap LED bulbs flickering at low dim levels. For the last one, raise gamma or brightness and see if it changes.

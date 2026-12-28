# XI Pattern Master

Plays looping video or panning images onto the XI pixel array, plus any other Art-Net DMX fixtures. Each set of fixtures is a **zone**. The app shows a live preview and runs fully offline.

## Rig defaults (zone 1, "Main Array")

| | |
|---|---|
| Protocol | Art-Net (DMX) |
| Node IP | 2.0.0.200, mask 255.0.0.0 |
| Net / Sub-Net | 0 / 3 |
| Universes | 0–11 (one per row) |
| Pixels | 12 rows × 35, single-channel luminance (L, 0–255) |
| Frame rate | 12 / 24 / 30 / 60 / 120 fps (Adjust tab), default 60 |

Every value is editable in the app (**Zones** tab) and saved to `xi_config.json`.

## Setup (Windows, no Python needed)

1. Download **XI-Pattern-Master-Windows.zip** from the [latest release](https://github.com/sophixi/xi-arcnet-pattern-master/releases/tag/latest) and unzip it anywhere on the show PC.
2. Set the show PC's network adapter to a static IP in the node's range, such as **2.0.0.10**, mask **255.0.0.0**.
3. Put videos and images in the `media` folder next to the exe, then run **XI Pattern Master.exe**.

Windows SmartScreen may warn the first time because the exe isn't code-signed. Click **More info → Run anyway**. Settings are saved to `xi_config.json` next to the exe, so the whole folder can be copied between PCs on a USB stick.

Every push to `main` rebuilds the exe automatically through GitHub Actions (`.github/workflows/build-exe.yml`). The build self-tests the exe before publishing it.

### Automatic updates

The exe checks GitHub every morning at **8:00**, or at the next launch if the PC was off then. If there's a new build, it downloads it, runs the new version's self-test, and only then swaps it in. It then restarts and resumes what was playing. The previous exe is kept as `XI Pattern Master.previous.exe`. Change the time, turn it off, or use **Check for updates now** under **Settings → Updates**. The check needs internet; if the PC is offline it quietly retries every 30 minutes.

### Running from source instead

Install Python 3.10+ (tick **Add python.exe to PATH**), run `setup_windows.bat` once while online, then use `run.bat`.

## Using it

- **Play tab:** drop `.mp4 / .mov / .gif` (looping video) or `.png / .jpg` (panning images) into `media\`, then press Rescan. Double-click a file to play it. This tab also has brightness, pan speed, pan direction and the video fit mode.
- **Built-in patterns (◆):** listed at the top of the playlist. There are 58, all grayscale: Noise, Caustics, Plasma, Stripes, Diagonal Stripes, Row Cascade (offset and random), Row Wave, Column Rain, Scanner, Ripples, Sparkle, Static, Breathe, Fire, Aurora, Lava Lamp, Spiral, Tunnel, Radar Sweep, Checkerboard, Heartbeat, Twinkle, Theater Chase, Snake, Wipe, Bounce, Equalizer, Fireflies, Lightning (it flashes on purpose), Bar Chase, Bar Fill, Ping Pong, Burst, Crossfire, Swap, Random Bars, Shooting Stars, Wave, Weave, Curtain, Diamonds, Rise, Gradient, Kaleidoscope, Pendulum, and 12 made for the stage's two rows of bars: Chevron, Center Out, Call and Answer, Pour, Carousel, Build, Scissors, Pinch, Wings, Candles, Pillars and Stabs (it flashes on purpose). On the ceiling array, Fire and Equalizer rise from both ends and meet in the middle. In XI Booking a pattern can also have up to 5 colours and be turned, mirrored or reversed. The **Pattern speed** and **Pattern scale** sliders adjust them. Per-bulb patterns (cascades, rain, scanner, sparkle, static) draw at the first enabled zone's resolution, so each bulb gets a crisp value.
- **Adjust tab:** frame rate, master brightness (0 = black, 0.5 = unchanged, 1 = white; applied after contrast), **contrast**, grayscale, pattern speed and scale, pan speed and direction, video fit, and **Reset look**.
- **Hue + Colour amount:** colours the source for zones with colour channels (RGB/RGBW pars, bars). Zones using `L` (the white main array) are never coloured and keep full brightness. Colour amount 0 means white, or the original colour when grayscale is off.
- **Grayscale checkbox:** on by default. Converts every video and image to black and white before output and preview, to match the white-only bulbs.
- **Show preview:** untick it during shows. The lights keep running at full frame rate, and CPU use drops to a few percent.
- **Test pattern:** lights each row in turn (pixel 1 full, the rest dim), then each column. Use it to check universe order and wiring direction before a show.
- **Zones tab:** each zone has its own IP, Net, Sub-Net, Universe, start channel, size, channel layout, serpentine/flip settings, brightness trim and **region**. The region is the part of the source image the zone samples. Set it by typing values or by click-dragging on the preview.
- **Settings tab:** sending network adapter, FPS, gamma, canvas size, media folder, and config import/export.

Keys (while not typing in a field): `space` pause · `n`/`p` next/previous · `t` test pattern · `b` blackout. Closing the app blacks out every zone.

### Areas, looks and scenes

- **Zones tab:** give each zone an **Area** (Bar, Hallway…). **Test this zone** lights only that zone with the test pattern.
- **Areas tab:** master and area dimmers, and each zone's **look**: *Follow main picture* (the original behaviour, the default), *Solid colour*, *Pattern* (its own pattern, colour, speed and size), *Media file*, or *Off*. White-only zones (layout `L`) get brightness and patterns, no colour.
- **Scenes tab:** a scene keeps every zone's look and fades to it. **Save as new…**, **Update**, double-click to play.
- **Settings → Start with Windows:** the exe starts at login, minimised, on the last scene (on by default).
- The status line shows whether each zone's Art-Net box answers (Art-Net poll every 10 seconds).

### Phone control (XI Booking → Lighting)

**Settings → Phone control → Connect** shows a 6-digit code: type it in XI Booking under **Lighting → Setup**. From then on the PC follows XI Booking (scenes, live changes, dimmers, blackout, tonight's cues) and reports its zones and box health. It only calls out, so nothing is opened on the venue network; the PC needs internet on its second network port. Any change made on the PC switches it to **Local** until **Back to remote** (Areas tab) or **Take back control** in XI Booking. Cues fire on this PC's clock, so they still fire if the internet drops; the last state is saved and comes back after a restart. Scenes are edited in XI Booking once connected.

XI Booking also sends the PC its light groups (**Lighting → Lights**), so new fixtures added there appear as zones by themselves. **Find boxes** there asks this PC to search the network for Art-Net boxes, **Test** and **Find and check** light one group or one light, and **Lighting → Setup** can start an update check. Scene changes arrive in under a second when the PC's internet is up.

**Backup page on the staff Wi-Fi:** if the internet drops, phones on the venue's Wi-Fi can still change scenes at the address **Lighting → Setup** shows (port 8787, with the PIN set there). Windows has to allow port 8787 on that network.

### Beat sync

**Settings → Beat sync** listens to the CDJs (Pro DJ Link) and pulses the lights on the beat when Beat sync is on in XI Booking or in the scene. **Nudge** shifts it if it feels early or late. With **Patterns move with the beat** ticked, patterns also follow the tempo. The PC's lighting port needs a second address, 169.254.10.10 mask 255.255.0.0, to hear CDJs that have no address of their own, and rekordbox can't run on the same PC.

### Lights flickering?

1. Check the status line. **TWO SENDERS** means something else, often Resolume, is sending to the same box: close it. **BEAT SYNC (pulsing)** means the pulse is on purpose.
2. Neither showing: suspect a DMX cable, a missing terminator, or bulbs that flicker when dimmed low. Raise the brightness and see if it stops.

### Adding more DMX lights

Click **Add** and set the zone up for the fixture:

- **Pars / wash lights:** set *Pixels across* to the number of fixtures and *Pixels down* to 1. Choose a layout such as `DRGB` (dimmer at full, then RGB) or `RGBW`. Each fixture takes the colour of its slice of the region. Leave *One row per universe* off; fixtures then fill channels in order from *Start channel*.
- **LED bars / tape:** set *Pixels across* to the pixel count and *Channels per pixel* to `RGB` or `GRB`. Large runs spill into the next universe automatically.
- **Single dimmer channels:** use layout `L` with a 1×1 zone.

Zones can share a universe, for example pars on channels 100+ of the array's universe. The app merges them and sends each universe once per frame. A zone that wouldn't fit inside 512 channels gets a ⚠ and isn't sent.

Layout letters: `L` luminance · `R G B W` colour · `A` amber · `D` fixed 255 · `0` fixed 0.

## Files

- `xi_pattern_master.py`: the app (Tkinter UI)
- `xi_patterns.py`: built-in patterns
- `xi_core.py`: engine (sources, zones, looks, scenes, Art-Net, box health). Running `python xi_core.py --headless` runs it without a window.
- `xi_link.py`: the link to XI Booking (pairing, remote/local, cues).
- `xi_beat.py`: beat sync. `xi_push.py`: instant changes from XI Booking. `xi_local.py`: the backup page. `xi_update.py`: the updater.
- `CLAUDE.md`: technical guide (architecture, pipeline, build/update) for anyone or any AI working on the code
- `xi_config.json`: your settings, created on first run (git-ignored)

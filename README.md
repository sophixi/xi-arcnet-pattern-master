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

Every value is editable in the app (**Zones** tab) and saved to `xi_config.json`.

## Setup (Windows)

1. Install Python 3.10+ from python.org and tick **Add python.exe to PATH**.
2. Double-click `setup_windows.bat` once while online.
3. Set the show PC's network adapter to a static IP in the node's range, such as **2.0.0.10**, mask **255.0.0.0**.
4. Double-click `run.bat`.

If you don't want Python on the show PC, run `build_exe.bat` on any online PC and copy `dist\XI Pattern Master\` across.

## Using it

- **Play tab:** drop `.mp4 / .mov / .gif` (looping video) or `.png / .jpg` (panning images) into `media\`, then press Rescan. Double-click a file to play it. This tab also has brightness, pan speed, pan direction and the video fit mode.
- **Test pattern:** lights each row in turn (pixel 1 full, the rest dim), then each column. Use it to check universe order and wiring direction before a show.
- **Zones tab:** each zone has its own IP, Net, Sub-Net, Universe, start channel, size, channel layout, serpentine/flip settings, brightness trim and **region**. The region is the part of the source image the zone samples. Set it by typing values or by click-dragging on the preview.
- **Settings tab:** sending network adapter, FPS, gamma, canvas size, media folder, and config import/export.

Keys (while not typing in a field): `space` pause · `n`/`p` next/previous · `t` test pattern · `b` blackout. Closing the app blacks out every zone.

### Adding more DMX lights

Click **Add** and set the zone up for the fixture:

- **Pars / wash lights:** set *Pixels across* to the number of fixtures and *Pixels down* to 1. Choose a layout such as `DRGB` (dimmer at full, then RGB) or `RGBW`. Each fixture takes the colour of its slice of the region. Leave *One row per universe* off; fixtures then fill channels in order from *Start channel*.
- **LED bars / tape:** set *Pixels across* to the pixel count and *Channels per pixel* to `RGB` or `GRB`. Large runs spill into the next universe automatically.
- **Single dimmer channels:** use layout `L` with a 1×1 zone.

Zones can share a universe, for example pars on channels 100+ of the array's universe. The app merges them and sends each universe once per frame. A zone that wouldn't fit inside 512 channels gets a ⚠ and isn't sent.

Layout letters: `L` luminance · `R G B W` colour · `A` amber · `D` fixed 255 · `0` fixed 0.

## Files

- `xi_pattern_master.py`: the app (Tkinter UI)
- `xi_core.py`: engine (sources, zones, Art-Net). Running `python xi_core.py --headless` runs it without a window.
- `xi_config.json`: your settings, created on first run (git-ignored)

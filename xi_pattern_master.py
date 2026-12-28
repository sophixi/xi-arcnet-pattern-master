#!/usr/bin/env python3
"""
XI Pattern Master — play looping video / panning images onto the XI pixel array
and any other Art-Net DMX fixtures, organised as zones. Runs fully offline.

    python xi_pattern_master.py            (or double-click run.bat on Windows)

Settings live in xi_config.json next to this file and are saved automatically.
Keys (when not typing in a field): space pause, n/p next/prev, t test, b blackout.
"""
import datetime
import math
import os
import queue
import sys
import threading
import time
import tkinter as tk
from tkinter import colorchooser, filedialog, messagebox, simpledialog, ttk

import cv2
import numpy as np

import xi_core as core
import xi_link
import xi_local
import xi_push
import xi_update

APP = "XI Pattern Master"
HERE = os.path.dirname(os.path.abspath(sys.executable if getattr(sys, "frozen", False) else __file__))
CONFIG_PATH = os.path.join(HERE, "xi_config.json")
PREVIEW_W = 840
PREVIEW_FPS = 20
MAX_INSTALL_TRIES = 3      # a day


def high_res_timer():
    """Windows sleeps in ~15.6 ms steps by default, which caps output near 64 fps."""
    if sys.platform.startswith("win"):
        try:
            import ctypes
            ctypes.windll.winmm.timeBeginPeriod(1)
        except Exception:
            pass


RUN_KEY = r"Software\Microsoft\Windows\CurrentVersion\Run"


def apply_startup(on):
    """Start the exe at Windows login, minimised (HKCU Run key). Only for the Windows exe."""
    if not (sys.platform.startswith("win") and getattr(sys, "frozen", False)):
        return
    try:
        import winreg
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, RUN_KEY, 0, winreg.KEY_SET_VALUE) as k:
            if on:
                winreg.SetValueEx(k, APP, 0, winreg.REG_SZ, f'"{sys.executable}" --minimized')
            else:
                try:
                    winreg.DeleteValue(k, APP)
                except FileNotFoundError:
                    pass
    except OSError as e:
        print(f"start with Windows not changed: {e}", file=sys.stderr)


LAYOUT_PRESETS = ["L", "RGB", "GRB", "BRG", "RGBW", "GRBW", "DRGB", "DRGBW", "DRGB0", "RGBA", "RGBWA"]
ZONE_COLORS = [(0, 200, 255), (255, 160, 0), (120, 255, 120), (255, 90, 200), (90, 160, 255), (230, 230, 90)]


def to_photo(bgr):
    h, w = bgr.shape[:2]
    rgb = cv2.cvtColor(bgr, cv2.COLOR_BGR2RGB)
    return tk.PhotoImage(data=b"P6 %d %d 255\n" % (w, h) + rgb.tobytes(), format="PPM")


class App:
    def __init__(self, root):
        self.root = root
        self.cfg = core.load_config(CONFIG_PATH)
        if not os.path.exists(CONFIG_PATH):
            core.save_config(self.cfg, CONFIG_PATH)
        os.makedirs(self.media_dir(), exist_ok=True)
        self.engine = core.Engine(self.cfg, HERE)
        self.engine.listen_for_beats()
        self.link = xi_link.Link(self.cfg, self.engine, app_version=xi_update.BUILD_SHA[:12])
        self.link.on_change = self.on_link_change
        self.link.on_setup = self.on_link_setup
        # the local backup page on the staff Wi-Fi (Dec 18): reads a snapshot the Tk thread refreshes
        self._local_snap = self.link.local_snapshot()
        self.local = xi_local.LocalServer(lambda: self._local_snap)
        self._local_check = 0.0
        self._link_ui_at = 0.0
        self.sel = 0 if self.cfg["zones"] else -1
        self._loading_form = False
        self._form_zone = ""      # id of the zone the Zones form shows
        self._save_pending = None
        self._drag = None
        self._preview_size = (PREVIEW_W, 1)
        self._last = self._next = self._fps_t = self._last_draw = time.perf_counter()
        self._fps_n = 0
        self.actual_fps = 0.0

        root.title(APP)
        root.configure(bg="#111")
        root.minsize(1180, 640)
        try:
            ttk.Style().theme_use("clam")
        except tk.TclError:
            pass
        self._build()
        apply_startup(self.cfg["start_with_windows"])
        if "--minimized" in sys.argv:
            root.iconify()
        self.refresh_playlist()
        self.refresh_zone_list()
        self.load_zone_form()
        self._upd_q = queue.Queue()
        self._upd_busy = False
        self._upd_retry_at = 0.0
        self._upd_tries = 0        # installs that failed today
        self._upd_after = root.after(5000, self.update_tick)
        root.after(250, self.link_tick)
        root.bind_all("<KeyPress>", self.on_key)
        root.protocol("WM_DELETE_WINDOW", self.quit)
        self.loop()

    def media_dir(self):
        f = self.cfg["media_folder"]
        return f if os.path.isabs(f) else os.path.join(HERE, f)

    # ------------------------------------------------------------ layout ----
    def _build(self):
        left = tk.Frame(self.root, bg="#111")
        left.pack(side="left", fill="both", expand=True, padx=8, pady=8)
        right = ttk.Frame(self.root, width=360)
        right.pack(side="right", fill="y", padx=(0, 8), pady=8)

        tk.Label(left, text="SOURCE  (drag to set the selected zone's region)", fg="#888", bg="#111",
                 anchor="w").pack(fill="x")
        self.src_label = tk.Label(left, bg="#000", cursor="crosshair")
        self.src_label.pack(anchor="w")
        self.src_label.bind("<ButtonPress-1>", self.drag_start)
        self.src_label.bind("<B1-Motion>", self.drag_move)
        self.src_label.bind("<ButtonRelease-1>", self.drag_end)
        self.zone_title = tk.Label(left, text="", fg="#888", bg="#111", anchor="w")
        self.zone_title.pack(fill="x", pady=(10, 0))
        self.zone_label = tk.Label(left, bg="#000")
        self.zone_label.pack(anchor="w")
        self.status = tk.Label(left, text="", fg="#ccc", bg="#111", anchor="w", justify="left",
                               font=("Consolas", 10), wraplength=PREVIEW_W)  # a long line must not widen the window
        self.status.pack(fill="x", side="bottom", pady=(6, 0))

        nb = ttk.Notebook(right)
        nb.pack(fill="both", expand=True)
        self._build_play(nb)
        self._build_areas(nb)
        self._build_scenes(nb)
        self._build_adjust(nb)
        self._build_zones(nb)
        self._build_settings(nb)

    def _build_play(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Play")
        bar = ttk.Frame(f)
        bar.pack(fill="x")
        ttk.Button(bar, text="◀ Prev", command=lambda: self.engine.step(-1)).pack(side="left", expand=True, fill="x")
        self.pause_btn = ttk.Button(bar, text="Pause", command=self.toggle_pause)
        self.pause_btn.pack(side="left", expand=True, fill="x")
        ttk.Button(bar, text="Next ▶", command=lambda: self.engine.step(1)).pack(side="left", expand=True, fill="x")
        bar2 = ttk.Frame(f)
        bar2.pack(fill="x", pady=(4, 8))
        self.v_preview = tk.BooleanVar(value=True)
        ttk.Checkbutton(f, text="Show preview (untick during shows to save CPU)",
                        variable=self.v_preview).pack(anchor="w", pady=(0, 4))
        self.test_btn = ttk.Button(bar2, text="Test pattern", command=self.toggle_test)
        self.test_btn.pack(side="left", expand=True, fill="x")
        self.bo_btn = ttk.Button(bar2, text="Blackout", command=self.toggle_blackout)
        self.bo_btn.pack(side="left", expand=True, fill="x")

        ttk.Label(f, text="Patterns ◆ and media (double-click to play)").pack(anchor="w")
        lf = ttk.Frame(f)
        lf.pack(fill="both", expand=True)
        self.playlist = tk.Listbox(lf, height=20, activestyle="none", exportselection=False)
        sb = ttk.Scrollbar(lf, command=self.playlist.yview)
        self.playlist.configure(yscrollcommand=sb.set)
        self.playlist.pack(side="left", fill="both", expand=True)
        sb.pack(side="right", fill="y")
        self.playlist.bind("<Double-Button-1>", lambda e: self.play_selected())
        bar3 = ttk.Frame(f)
        bar3.pack(fill="x", pady=4)
        ttk.Button(bar3, text="Rescan", command=self.rescan).pack(side="left", expand=True, fill="x")
        ttk.Button(bar3, text="Open media folder", command=self.open_media_folder).pack(side="left", expand=True, fill="x")


    def _build_areas(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Areas")
        self._area_loading = False
        self.console_bar = ttk.Frame(f)
        ttk.Label(self.console_bar, text="A CONSOLE RUNS THE LIGHTS. This PC sends nothing until you take them back.", foreground="#b00020",
                  wraplength=330, justify="left").pack(anchor="w")
        ttk.Button(self.console_bar, text="Take the lights back", command=self.take_back).pack(anchor="w", pady=(2, 8))
        self.local_bar = ttk.Frame(f)
        self.local_label = ttk.Label(self.local_bar, text="", foreground="#a15c00", wraplength=330, justify="left")
        self.local_label.pack(anchor="w")
        ttk.Button(self.local_bar, text="Back to remote (follow XI Booking)", command=self.back_to_remote).pack(anchor="w", pady=(2, 8))
        ttk.Label(f, text="DIMMERS", foreground="#777").pack(anchor="w")
        row = ttk.Frame(f)
        row.pack(fill="x")
        ttk.Label(row, text="Master", width=12).pack(side="left")
        self.v_master = tk.DoubleVar(value=self.cfg["master_level"])
        ttk.Scale(row, from_=0, to=1, variable=self.v_master,
                  command=lambda _=None: self.set_master(self.v_master.get())).pack(
            side="left", fill="x", expand=True)
        self.area_frame = ttk.Frame(f)
        self.area_frame.pack(fill="x")
        self._area_keys = None

        ttk.Label(f, text="LOOK", foreground="#777").pack(anchor="w", pady=(14, 0))
        lf = ttk.Frame(f)
        lf.pack(fill="x")
        self.lv = {}

        def combo(r, label, key, values):
            ttk.Label(lf, text=label).grid(row=r, column=0, sticky="w", pady=2)
            v = tk.StringVar()
            cb = ttk.Combobox(lf, textvariable=v, values=values, state="readonly", width=22)
            cb.grid(row=r, column=1, sticky="we", pady=2)
            cb.bind("<<ComboboxSelected>>", lambda e: self.on_look_field(key))
            self.lv[key] = (v, cb)

        combo(0, "Zone", "zone", [])
        combo(1, "Shows", "mode", [core.LOOK_LABELS[m] for m in core.LOOK_MODES])
        ttk.Label(lf, text="Colour").grid(row=2, column=0, sticky="w", pady=2)
        cr = ttk.Frame(lf)
        cr.grid(row=2, column=1, sticky="w")
        self.sw1 = tk.Label(cr, width=3, bg="#ffffff", relief="groove")
        self.sw1.pack(side="left")
        self.btn_c1 = ttk.Button(cr, text="Pick…", command=lambda: self.pick_color("color"))
        self.btn_c1.pack(side="left", padx=4)
        ttk.Label(lf, text="Pattern dark end").grid(row=3, column=0, sticky="w", pady=2)
        cr2 = ttk.Frame(lf)
        cr2.grid(row=3, column=1, sticky="w")
        self.sw2 = tk.Label(cr2, width=3, bg="#000000", relief="groove")
        self.sw2.pack(side="left")
        self.btn_c2 = ttk.Button(cr2, text="Pick…", command=lambda: self.pick_color("color2"))
        self.btn_c2.pack(side="left", padx=4)
        combo(4, "Pattern", "pattern", list(core.xi_patterns.PATTERNS))
        combo(5, "Media file", "media", [])
        for r, (key, label, lo, hi) in enumerate((("level", "Brightness", 0, 1), ("speed", "Speed", 0, 3),
                                                  ("scale", "Size", 0.25, 3)), start=6):
            ttk.Label(lf, text=label).grid(row=r, column=0, sticky="w", pady=2)
            v = tk.DoubleVar(value=1.0)
            sc = ttk.Scale(lf, from_=lo, to=hi, variable=v, command=lambda _=None, k=key: self.on_look_field(k))
            sc.grid(row=r, column=1, sticky="we", pady=2)
            self.lv[key] = (v, sc)
        lf.columnconfigure(1, weight=1)
        self.white_note = ttk.Label(f, text="", foreground="#777", wraplength=330, justify="left")
        self.white_note.pack(anchor="w", pady=(6, 0))
        self.refresh_areas()

    def _build_scenes(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Scenes")
        ttk.Label(f, text="Double-click a scene to play it").pack(anchor="w")
        self.scene_list = tk.Listbox(f, height=10, activestyle="none", exportselection=False)
        self.scene_list.pack(fill="x")
        self.scene_list.bind("<Double-Button-1>", lambda e: self.scene_play())
        self.scene_list.bind("<<ListboxSelect>>", lambda e: self.load_scene_form())
        bar = ttk.Frame(f)
        bar.pack(fill="x", pady=4)
        ttk.Button(bar, text="Play", command=self.scene_play).pack(side="left", expand=True, fill="x")
        self.scene_edit_btns = [ttk.Button(bar, text="Save as new…", command=self.scene_new),
                                ttk.Button(bar, text="Update", command=self.scene_update)]
        bar2 = ttk.Frame(f)
        bar2.pack(fill="x")
        self.scene_edit_btns += [ttk.Button(bar2, text="Rename…", command=self.scene_rename),
                                 ttk.Button(bar2, text="Delete", command=self.scene_delete)]
        for b in self.scene_edit_btns:
            b.pack(side="left", expand=True, fill="x")
        self.scene_note = ttk.Label(f, text="", foreground="#777", wraplength=330, justify="left")
        self.scene_note.pack(anchor="w", pady=(4, 0))
        form = ttk.Frame(f)
        form.pack(fill="x", pady=(10, 0))
        ttk.Label(form, text="Fade in (seconds)").grid(row=0, column=0, sticky="w")
        self.v_fade = tk.StringVar()
        ttk.Combobox(form, textvariable=self.v_fade, values=["0", "1", "2", "3", "5", "10"], width=6).grid(
            row=0, column=1, sticky="w", padx=4)
        self.v_fade.trace_add("write", lambda *_: self.on_scene_field())
        self.v_renter = tk.BooleanVar()
        ttk.Checkbutton(form, text="OK for renters", variable=self.v_renter,
                        command=self.on_scene_field).grid(row=1, column=0, columnspan=2, sticky="w", pady=(4, 0))
        ttk.Label(f, text=("Save as new keeps every zone's current look. Update replaces the selected "
                           "scene with what's showing now."), foreground="#777", wraplength=330,
                  justify="left").pack(anchor="w", pady=(10, 0))
        self._scene_loading = False
        self.refresh_scenes()

    def _build_adjust(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Adjust")
        self.vars = {}
        ttk.Label(f, text="LOOK", foreground="#777").pack(anchor="w")
        self._slider(f, "Master brightness  (0 black · 0.5 normal · 1 white)", "brightness", 0, 1)
        self._slider(f, "Contrast", "contrast", 0, 3)
        self.v_gray = tk.BooleanVar(value=self.cfg["grayscale"])
        ttk.Checkbutton(f, text="Grayscale (black & white source)", variable=self.v_gray,
                        command=lambda: self.set_global("grayscale", self.v_gray.get())).pack(anchor="w", pady=(6, 0))

        ttk.Label(f, text="COLOUR (RGB zones only: white L bulbs stay white)", foreground="#777").pack(anchor="w", pady=(14, 0))
        hue_row = self._slider(f, "Hue", "hue", 0, 360, fmt="{:.0f}°")
        self.swatch = tk.Label(hue_row, width=3, bg="#ffffff", relief="groove")
        self.swatch.pack(side="right", padx=(4, 0))
        self._slider(f, "Colour amount (0 = white / original)", "tint", 0, 1)

        ttk.Label(f, text="PATTERNS & MOTION", foreground="#777").pack(anchor="w", pady=(14, 0))
        frow = ttk.Frame(f)
        frow.pack(fill="x", pady=(6, 0))
        ttk.Label(frow, text="Frame rate").pack(side="left")
        self.v_fps = tk.StringVar(value=f"{self.cfg['fps']} fps")
        fcb = ttk.Combobox(frow, textvariable=self.v_fps, values=[f"{o} fps" for o in core.FPS_OPTIONS],
                           width=8, state="readonly")
        fcb.pack(side="left", padx=4)
        fcb.bind("<<ComboboxSelected>>", lambda e: self.set_global("fps", int(self.v_fps.get().split()[0])))
        self.fps_label = ttk.Label(frow, text="", foreground="#777")
        self.fps_label.pack(side="left", padx=6)
        self._slider(f, "Pattern speed", "pattern_speed", 0, 3)
        self._slider(f, "Pattern scale", "pattern_scale", 0.25, 3)
        self._slider(f, "Pan speed (screens / sec)", "pan_speed", 0, 1)
        row = ttk.Frame(f)
        row.pack(fill="x", pady=(8, 0))
        ttk.Label(row, text="Pan direction").pack(side="left")
        self.v_dir = tk.StringVar(value=self.cfg["pan_dir"])
        cb = ttk.Combobox(row, textvariable=self.v_dir, values=core.PAN_DIRS, width=8, state="readonly")
        cb.pack(side="left", padx=4)
        cb.bind("<<ComboboxSelected>>", lambda e: self.set_global("pan_dir", self.v_dir.get()))
        ttk.Label(row, text="Video fit").pack(side="left", padx=(8, 0))
        self.v_fit = tk.StringVar(value=self.cfg["fit"])
        cb2 = ttk.Combobox(row, textvariable=self.v_fit, values=core.FIT_MODES, width=8, state="readonly")
        cb2.pack(side="left", padx=4)
        cb2.bind("<<ComboboxSelected>>", lambda e: self.set_global("fit", self.v_fit.get()))
        ttk.Button(f, text="Reset look", command=self.reset_look).pack(anchor="w", pady=(14, 0))
        self.update_swatch()

    def _slider(self, parent, label, key, lo, hi, fmt="{:.2f}"):
        ttk.Label(parent, text=label).pack(anchor="w", pady=(6, 0))
        row = ttk.Frame(parent)
        row.pack(fill="x")
        var = tk.DoubleVar(value=self.cfg[key])
        self.vars[key] = var
        val = ttk.Label(row, width=6, text=fmt.format(var.get()))
        val.pack(side="right")

        def changed(*_):
            try:
                v = round(var.get(), 2)
            except tk.TclError:
                return
            val.configure(text=fmt.format(v))
            if self.cfg.get(key) != v:
                self.set_global(key, v)
            if key in ("hue", "tint"):
                self.update_swatch()
        var.trace_add("write", changed)
        ttk.Scale(row, from_=lo, to=hi, variable=var).pack(side="left", fill="x", expand=True)
        return row

    def update_swatch(self):
        if not hasattr(self, "swatch"):
            return
        b, g, r = core.tint_color(self.cfg["hue"], self.cfg["tint"])
        self.swatch.configure(bg=f"#{r:02x}{g:02x}{b:02x}")

    def reset_look(self):
        for k in ("brightness", "contrast", "hue", "tint", "pattern_speed", "pattern_scale", "pan_speed"):
            self.vars[k].set(core.DEFAULT_CONFIG[k])

    def _build_zones(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Zones")
        self.zone_list = tk.Listbox(f, height=6, activestyle="none", exportselection=False)
        self.zone_list.pack(fill="x")
        self.zone_list.bind("<<ListboxSelect>>", self.on_zone_select)
        bar = ttk.Frame(f)
        bar.pack(fill="x", pady=4)
        for txt, cmd in (("Add", self.zone_add), ("Duplicate", self.zone_dup), ("Delete", self.zone_del),
                         ("▲", lambda: self.zone_move(-1)), ("▼", lambda: self.zone_move(1))):
            ttk.Button(bar, text=txt, command=cmd, width=8 if len(txt) > 1 else 3).pack(side="left", expand=True, fill="x")

        form = ttk.Frame(f)
        form.pack(fill="x", pady=(6, 0))
        self.zv = {}
        fields = [
            ("name", "Name", "str"), ("area", "Area (e.g. Bar)", "str"), ("enabled", "Enabled", "bool"),
            ("ip", "Node IP", "str"),
            ("net", "Net (0-127)", "int"), ("subnet", "Sub-Net (0-15)", "int"),
            ("universe", "Universe (0-15)", "int"), ("start_channel", "Start channel (1-512)", "int"),
            ("cols", "Pixels across", "int"), ("rows", "Pixels down", "int"),
            ("layout", "Channels per pixel", "layout"), ("row_per_universe", "One row per universe", "bool"),
            ("serpentine", "Serpentine (snake) rows", "bool"), ("flip_x", "Flip horizontal", "bool"),
            ("flip_y", "Flip vertical", "bool"), ("brightness", "Zone brightness (0-1)", "float"),
        ]
        for i, (key, label, kind) in enumerate(fields):
            ttk.Label(form, text=label).grid(row=i, column=0, sticky="w", pady=1)
            if kind == "bool":
                v = tk.BooleanVar()
                w = ttk.Checkbutton(form, variable=v)
            elif kind == "layout":
                v = tk.StringVar()
                w = ttk.Combobox(form, textvariable=v, values=LAYOUT_PRESETS, width=16)
            else:
                v = tk.StringVar()
                w = ttk.Entry(form, textvariable=v, width=18)
            w.grid(row=i, column=1, sticky="we", pady=1)
            v.trace_add("write", lambda *_: self.on_zone_field())
            self.zv[key] = (v, kind)
        r = len(fields)
        ttk.Label(form, text="Region x y w h (0-1)").grid(row=r, column=0, sticky="w", pady=1)
        rg = ttk.Frame(form)
        rg.grid(row=r, column=1, sticky="we")
        self.region_vars = []
        for _ in range(4):
            v = tk.StringVar()
            ttk.Entry(rg, textvariable=v, width=5).pack(side="left")
            v.trace_add("write", lambda *_: self.on_zone_field())
            self.region_vars.append(v)
        ttk.Button(form, text="Full canvas", command=lambda: self.set_region((0, 0, 1, 1))).grid(
            row=r + 1, column=1, sticky="w")
        form.columnconfigure(1, weight=1)
        self.zone_test_btn = ttk.Button(f, text="Test this zone", command=self.toggle_zone_test)
        self.zone_test_btn.pack(anchor="w", pady=(6, 0))
        self.zone_info = ttk.Label(f, text="", wraplength=330, justify="left", foreground="#555")
        self.zone_info.pack(fill="x", pady=(8, 0))
        ttk.Label(f, text="Layout letters: L lum, R G B W colour, A amber,\nD fixed 255 (dimmer), 0 fixed 0 (strobe etc.)",
                  foreground="#777").pack(anchor="w", pady=(6, 0))

    def _build_settings(self, nb):
        f = ttk.Frame(nb, padding=8)
        nb.add(f, text="Settings")
        self.sv = {}
        rows = [("bind_ip", "Send from local IP (blank = auto)"), ("gamma", "Gamma (1 = linear)"), ("canvas_w", "Canvas width"), ("canvas_h", "Canvas height"),
                ("media_folder", "Media folder")]
        for i, (k, label) in enumerate(rows):
            ttk.Label(f, text=label).grid(row=i, column=0, sticky="w", pady=2)
            v = tk.StringVar(value=str(self.cfg[k]))
            ttk.Entry(f, textvariable=v, width=20).grid(row=i, column=1, sticky="we", pady=2)
            self.sv[k] = v
        n = len(rows)
        ttk.Button(f, text="Browse media folder…", command=self.browse_media).grid(row=n, column=1, sticky="w")
        ttk.Button(f, text="Apply", command=self.apply_settings).grid(row=n + 1, column=1, sticky="w", pady=8)
        ttk.Label(f, text=("Canvas aspect should match the main array\n(35 x 12 → e.g. 350 x 120).\n\n"
                           "Your PC's network adapter needs an IP in the\nnode's range: e.g. 2.0.0.10, mask 255.0.0.0.\n\n"
                           "Settings save automatically to xi_config.json."),
                  foreground="#666", justify="left").grid(row=n + 2, column=0, columnspan=2, sticky="w", pady=8)
        bar = ttk.Frame(f)
        bar.grid(row=n + 3, column=0, columnspan=2, sticky="we")
        ttk.Button(bar, text="Export config…", command=self.export_cfg).pack(side="left")
        ttk.Button(bar, text="Import config…", command=self.import_cfg).pack(side="left", padx=4)

        self.v_startup = tk.BooleanVar(value=self.cfg["start_with_windows"])
        ttk.Checkbutton(f, text="Start with Windows (minimised, last scene)", variable=self.v_startup,
                        command=self.toggle_startup).grid(row=n + 5, column=0, columnspan=2, sticky="w", pady=(10, 0))
        lk = ttk.LabelFrame(f, text="Phone control (XI Booking → Lighting)", padding=6)
        lk.grid(row=n + 6, column=0, columnspan=2, sticky="we", pady=(14, 0))
        urow = ttk.Frame(lk)
        urow.pack(fill="x")
        ttk.Label(urow, text="Address").pack(side="left")
        self.v_burl = tk.StringVar(value=self.cfg["booking_url"])
        ttk.Entry(urow, textvariable=self.v_burl, width=28).pack(side="left", padx=4, fill="x", expand=True)
        brow = ttk.Frame(lk)
        brow.pack(fill="x", pady=(4, 0))
        self.connect_btn = ttk.Button(brow, text="Connect", command=self.link_connect)
        self.connect_btn.pack(side="left")
        self.unpair_btn = ttk.Button(brow, text="Disconnect", command=self.link_unpair)
        self.unpair_btn.pack(side="left", padx=4)
        self.pair_code_label = tk.Label(lk, text="", font=("Consolas", 22, "bold"), fg="#222")
        self.pair_code_label.pack(anchor="w")
        self.link_status = ttk.Label(lk, text="", foreground="#555", wraplength=320, justify="left")
        self.link_status.pack(anchor="w")
        bt = ttk.LabelFrame(f, text="Beat sync (DJ booth, Pro DJ Link)", padding=6)
        bt.grid(row=n + 7, column=0, columnspan=2, sticky="we", pady=(14, 0))
        brow2 = ttk.Frame(bt)
        brow2.pack(fill="x")
        ttk.Label(brow2, text="Nudge (ms, + = later)").pack(side="left")
        self.v_nudge = tk.IntVar(value=self.cfg["beat_nudge_ms"])
        sp = ttk.Spinbox(brow2, from_=-300, to=300, increment=10, width=6, textvariable=self.v_nudge, command=self.set_nudge)
        sp.pack(side="left", padx=4)
        for ev in ("<Return>", "<FocusOut>"):  # typed instead of clicked
            sp.bind(ev, lambda e: self.set_nudge())
        self.v_beat_motion = tk.BooleanVar(value=self.cfg.get("beat_motion", True))
        ttk.Checkbutton(bt, text="Patterns move with the beat when Beat sync is on", variable=self.v_beat_motion,
                        command=lambda: self.set_global("beat_motion", bool(self.v_beat_motion.get()))).pack(anchor="w", pady=(4, 0))
        self.beat_status = ttk.Label(bt, text="", foreground="#555", wraplength=320, justify="left")
        self.beat_status.pack(anchor="w")
        up = ttk.LabelFrame(f, text="Updates", padding=6)
        up.grid(row=n + 8, column=0, columnspan=2, sticky="we", pady=(14, 0))
        ttk.Label(up, text=f"Version: {xi_update.version_text()}").pack(anchor="w")
        row = ttk.Frame(up)
        row.pack(fill="x", pady=(4, 0))
        self.v_auto = tk.BooleanVar(value=self.cfg["auto_update"])
        ttk.Checkbutton(row, text="Auto-update every day at", variable=self.v_auto,
                        command=lambda: self.set_global("auto_update", self.v_auto.get())).pack(side="left")
        self.v_uhour = tk.StringVar(value=f"{self.cfg['update_hour']:02d}:00")
        hcb = ttk.Combobox(row, textvariable=self.v_uhour, values=[f"{h:02d}:00" for h in range(24)],
                           width=6, state="readonly")
        hcb.pack(side="left", padx=4)
        hcb.bind("<<ComboboxSelected>>",
                 lambda e: self.set_global("update_hour", int(self.v_uhour.get()[:2])))
        ttk.Button(up, text="Check for updates now", command=lambda: self.start_update_check(manual=True)).pack(
            anchor="w", pady=(6, 0))
        self.update_status = ttk.Label(up, text="", foreground="#555", wraplength=320, justify="left")
        self.update_status.pack(anchor="w", pady=(4, 0))
        if not xi_update.can_self_update():
            self.set_update_status("Auto-install only works in the Windows .exe. "
                                              "Running from source: update with git pull.")
        f.columnconfigure(1, weight=1)

    # ------------------------------------------------------------ actions ---
    def set_global(self, key, value):
        self.cfg[key] = value
        self.schedule_save()

    def set_nudge(self):
        try:
            v = int(core.clamp(int(self.v_nudge.get()), -300, 300))
        except (tk.TclError, ValueError):
            v = self.cfg["beat_nudge_ms"]
        self.v_nudge.set(v)
        if v != self.cfg["beat_nudge_ms"]:
            self.set_global("beat_nudge_ms", v)

    def schedule_save(self):
        if self._save_pending:
            self.root.after_cancel(self._save_pending)
        self._save_pending = self.root.after(600, self.save_now)

    def save_now(self):
        self._save_pending = None
        try:
            core.save_config(self.cfg, CONFIG_PATH)
        except OSError as e:
            self.status.configure(text=f"Could not save settings: {e}")

    def toggle_pause(self):
        self.engine.paused = not self.engine.paused

    def toggle_test(self):
        self.engine.test_mode = not self.engine.test_mode or not self.engine.playlist
        self.engine.test_t = 0.0

    def toggle_blackout(self):
        self.link.go_local()
        self.engine.blackout = not self.engine.blackout

    def refresh_playlist(self):
        self.playlist.delete(0, "end")
        for p in self.engine.playlist:
            self.playlist.insert("end", core.display_name(p))

    def rescan(self):
        self.engine.rescan()
        self.refresh_playlist()

    def play_selected(self):
        s = self.playlist.curselection()
        if s:
            self.engine.load(s[0])
            self.schedule_save()  # remember what's playing

    def open_media_folder(self):
        d = self.media_dir()
        os.makedirs(d, exist_ok=True)
        if sys.platform.startswith("win"):
            os.startfile(d)  # noqa
        elif sys.platform == "darwin":
            os.system(f'open "{d}"')
        else:
            os.system(f'xdg-open "{d}" >/dev/null 2>&1 &')

    def browse_media(self):
        d = filedialog.askdirectory(initialdir=self.media_dir())
        if d:
            self.sv["media_folder"].set(d)
            self.apply_settings()

    def apply_settings(self):
        raw = dict(self.cfg)
        for k, v in self.sv.items():
            raw[k] = v.get().strip()
        try:
            new = core.normalize_config(raw)
        except (ValueError, TypeError) as e:
            messagebox.showerror(APP, f"Invalid setting: {e}")
            return
        for k in self.sv:
            self.cfg[k] = new[k]
            self.sv[k].set(str(new[k]))
        self.engine.rescan()
        self.refresh_playlist()
        self.schedule_save()

    def export_cfg(self):
        p = filedialog.asksaveasfilename(defaultextension=".json", initialfile="xi_config.json")
        if p:
            core.save_config(self.cfg, p)

    def import_cfg(self):
        p = filedialog.askopenfilename(filetypes=[("JSON", "*.json")])
        if not p:
            return
        try:  # a wrong or damaged file must not replace the settings with defaults
            new = core.read_config(p)
        except (OSError, *core.BAD_CONFIG) as e:
            messagebox.showerror(APP, f"That file can't be used, so nothing was changed.\n\n{e}")
            return
        self.cfg.clear()
        self.cfg.update(new)
        self.show_settings()
        self.sel = 0 if self.cfg["zones"] else -1
        self.engine.rescan()
        self.refresh_playlist()
        self.refresh_zone_list()
        self.load_zone_form()
        self.v_master.set(self.cfg["master_level"])
        self._area_keys = None
        self.refresh_areas()
        self.refresh_scenes()
        self.schedule_save()

    # areas and looks
    def refresh_areas(self):
        """Rebuild the area dimmers and the zone picker when zones or areas change."""
        zones = self.cfg["zones"]
        keys = (tuple(core.area_names(zones)), tuple(z["name"] for z in zones))
        if keys != self._area_keys:
            self._area_keys = keys
            for w in self.area_frame.winfo_children():
                w.destroy()
            for a in core.area_names(zones):
                if not a:
                    continue
                row = ttk.Frame(self.area_frame)
                row.pack(fill="x")
                ttk.Label(row, text=a[:14], width=12).pack(side="left")
                v = tk.DoubleVar(value=self.cfg["area_levels"].get(a, 1.0))
                ttk.Scale(row, from_=0, to=1, variable=v,
                          command=lambda _=None, a=a, v=v: self.set_area_level(a, v.get())).pack(
                    side="left", fill="x", expand=True)
            self.lv["zone"][1].configure(values=[self.zone_pick_name(i, z) for i, z in enumerate(zones)])
        self.lv["media"][1].configure(values=[os.path.basename(p) for p in self.engine.playlist
                                              if not p.startswith(core.PATTERN_PREFIX)])
        self.load_look_form()

    def zone_pick_name(self, i, z):
        return f"{i + 1}. {z['name']}" + (f"  ({z['area']})" if z["area"] else "")

    def set_area_level(self, area, v):
        self.link.go_local()
        self.cfg["area_levels"][area] = round(float(v), 2)
        self.schedule_save()

    def load_look_form(self):
        zones = self.cfg["zones"]
        if not (0 <= self.sel < len(zones)):
            return
        self._area_loading = True
        try:
            z = zones[self.sel]
            lk = z["look"]
            self.lv["zone"][0].set(self.zone_pick_name(self.sel, z))
            self.lv["mode"][0].set(core.LOOK_LABELS[lk["mode"]])
            self.lv["pattern"][0].set(lk["pattern"])
            self.lv["media"][0].set(lk["media"])
            for k in ("level", "speed", "scale"):
                self.lv[k][0].set(lk[k])
            self.sw1.configure(bg=lk["color"])
            self.sw2.configure(bg=lk["color2"])
            white = core.is_white_only(z["layout"])
            mode = lk["mode"]
            on = {"pattern": mode == "pattern", "media": mode == "media",
                  "speed": mode in ("pattern", "media", "draw"), "scale": mode == "pattern", "level": mode != "off"}
            for k, enabled in on.items():
                self.lv[k][1].configure(state=("readonly" if k in ("pattern", "media") else "normal") if enabled else "disabled")
            self.btn_c1.configure(state="normal" if mode in ("solid", "pattern") and not white else "disabled")
            self.btn_c2.configure(state="normal" if mode == "pattern" and not white else "disabled")
            notes = {"follow": "Follow main picture: this zone shows its region of what's on the Play tab.",
                     "draw": "Words or drawing: set from Lighting → Live on a phone. Speed 0 = still.",
                     "media": "Still pictures: speed 0 = still, more = scrolling."}
            note = notes.get(mode, "")
            if white and mode not in ("draw", "media"):
                note = "White-only bulbs: brightness and patterns, no colour."
            self.white_note.configure(text=note)
        finally:
            self._area_loading = False

    def on_look_field(self, key):
        if self._area_loading:
            return
        zones = self.cfg["zones"]
        if key == "zone":
            names = [self.zone_pick_name(i, z) for i, z in enumerate(zones)]
            if self.lv["zone"][0].get() in names:
                self.sel = names.index(self.lv["zone"][0].get())
                self.refresh_zone_list()
                self.load_zone_form()
                self.load_look_form()
            return
        if not (0 <= self.sel < len(zones)):
            return
        lk = dict(zones[self.sel]["look"])
        if key == "mode":
            labels = {v: k for k, v in core.LOOK_LABELS.items()}
            lk["mode"] = labels.get(self.lv["mode"][0].get(), "follow")
        elif key in ("pattern", "media"):
            lk[key] = self.lv[key][0].get()
        else:
            lk[key] = round(float(self.lv[key][0].get()), 2)
        self.change_look(self.sel, lk)
        if key in ("mode", "pattern", "media"):
            self.load_look_form()

    def change_look(self, i, look):
        """A look change made on this PC."""
        self.link.go_local()
        # this window sets one look for the whole zone: a timeline or single lights set in XI Booking end here
        self.engine.set_look(i, core.one_look(look))
        self.schedule_save()
        self.refresh_scenes()

    def pick_color(self, key):
        if not (0 <= self.sel < len(self.cfg["zones"])):
            return
        lk = dict(self.cfg["zones"][self.sel]["look"])
        got = colorchooser.askcolor(color=lk[key], title="Pick a colour")
        if got and got[1]:
            lk[key] = got[1]
            self.change_look(self.sel, lk)
            self.load_look_form()

    # scenes
    def scene_changed(self):
        """True when what's showing differs from the scene that was last played."""
        sc = self.engine.scene(self.cfg["current_scene"])
        if not sc:
            return False
        return any(z["id"] in sc["looks"] and sc["looks"][z["id"]] != z["look"] for z in self.cfg["zones"])

    def refresh_scenes(self):
        if not hasattr(self, "scene_list"):
            return
        keep = self.scene_list.curselection()
        self.scene_list.delete(0, "end")
        changed = self.scene_changed()
        for sc in self.cfg["scenes"]:
            on = sc["id"] == self.cfg["current_scene"]
            tag = ("  (changed)" if changed else "") if on else ""
            self.scene_list.insert("end", f"{'▶' if on else '  '} {sc['name']}{tag}")
        if keep and keep[0] < len(self.cfg["scenes"]):
            self.scene_list.selection_set(keep[0])
        paired = self.link.state == "paired"
        for b in self.scene_edit_btns:
            b.configure(state="disabled" if paired else "normal")
        self.scene_note.configure(text="Scenes come from XI Booking → Lighting → Scenes; edit them there. "
                                       "Play still works here (it switches this PC to Local)." if paired else "")
        self.load_scene_form()

    def selected_scene(self):
        s = self.scene_list.curselection()
        return self.cfg["scenes"][s[0]] if s and s[0] < len(self.cfg["scenes"]) else None

    def load_scene_form(self):
        sc = self.selected_scene()
        self._scene_loading = True
        self.v_fade.set(f"{sc['fade']:g}" if sc else "")
        self.v_renter.set(sc["renter_ok"] if sc else False)
        self._scene_loading = False

    def on_scene_field(self):
        sc = self.selected_scene()
        if self._scene_loading or not sc:
            return
        try:
            sc["fade"] = core.clamp(float(self.v_fade.get()), 0, core.MAX_FADE)
        except ValueError:
            pass
        sc["renter_ok"] = bool(self.v_renter.get())
        self.schedule_save()

    def scene_play(self):
        sc = self.selected_scene()
        if sc:
            self.link.go_local()
            self.engine.apply_scene(sc["id"])
            self.after_scene_change()

    def after_scene_change(self):
        self.schedule_save()
        self.refresh_scenes()
        self.load_look_form()

    def scene_new(self):
        name = simpledialog.askstring(APP, "Name for the new scene:", parent=self.root)
        if name and name.strip():
            self.engine.capture_scene(name.strip())
            self.after_scene_change()
            self.scene_list.selection_clear(0, "end")
            self.scene_list.selection_set(len(self.cfg["scenes"]) - 1)

    def scene_update(self):
        sc = self.selected_scene()
        if sc and messagebox.askyesno(APP, f"Replace '{sc['name']}' with what's showing now?"):
            self.engine.capture_scene(sc["name"], sc["fade"], sc["id"])
            self.after_scene_change()

    def scene_rename(self):
        sc = self.selected_scene()
        if sc:
            name = simpledialog.askstring(APP, "New name:", initialvalue=sc["name"], parent=self.root)
            if name and name.strip():
                sc["name"] = name.strip()[:60]
                self.after_scene_change()

    def scene_delete(self):
        sc = self.selected_scene()
        if sc and messagebox.askyesno(APP, f"Delete scene '{sc['name']}'?"):
            self.cfg["scenes"].remove(sc)
            if self.cfg["current_scene"] == sc["id"]:
                self.cfg["current_scene"] = ""
            self.after_scene_change()

    def set_master(self, v):
        self.link.go_local()
        self.set_global("master_level", round(float(v), 2))

    # XI Booking link
    def link_tick(self):
        """Every 50 ms: pick up what XI Booking (or the local page) sent, so a tap reaches the lights quickly. The
        screens, the update check and the local page's settings only every 250 ms or so."""
        try:
            self.link.fps = self.actual_fps
            changed = self.link.tick()
            while True:  # taps on the local page, applied here on the Tk thread
                try:
                    what = self.local.taps.get_nowait()
                except queue.Empty:
                    break
                changed |= self.link.apply_local(what)
            if changed:
                self.schedule_save()
            t = time.monotonic()
            if t - self._link_ui_at >= 0.25:
                self._link_ui_at = t
                req = self.link.update_request
                if req and req != self.cfg["update_check_done"]:
                    self.remote_update_check(req)
                self._local_snap = self.link.local_snapshot()
                if t >= self._local_check:
                    self._local_check = t + 10
                    self.local_page_check()
                self.refresh_link_ui()
        except Exception as e:  # the link must never stop the lights
            self.status.configure(text=f"XI Booking link error: {e}")
        self.root.after(50, self.link_tick)

    def local_page_check(self):
        """Listen on the Wi-Fi address while XI Booking has a PIN set (never the Art-Net port)."""
        pin = (self.link.payload or {}).get("local") if self.link.state == "paired" else None
        ip = self.cfg["local_ip"] if xi_local.usable_address(self.cfg["local_ip"], self.cfg["bind_ip"]) else ""
        ip = ip or (xi_local.wifi_address(self.cfg["bind_ip"]) if pin else "")
        self.local.configure(pin, ip)
        url = self.local.url
        if url != self.link.local_url:
            self.link.local_url = url
            self.link._status_dirty = True

    def on_link_change(self):
        """XI Booking changed scenes, looks or dimmers: bring the screens up to date."""
        self.v_master.set(self.cfg["master_level"])
        # Lights added or removed there move the zones along: stay on the same zone, not the same line
        ids = [z["id"] for z in self.cfg["zones"]]
        gone = self._form_zone not in ids
        self.sel = min(max(self.sel, 0), len(ids) - 1) if gone else ids.index(self._form_zone)
        self.refresh_zone_list()
        if gone:
            self.load_zone_form()
        self._area_keys = None
        self.refresh_areas()
        self.refresh_scenes()
        self.schedule_save()

    def on_link_setup(self):
        """Zones or settings changed from a phone (Boxes & zones): show the new values on every tab."""
        zones = self.cfg["zones"]
        ids = [z["id"] for z in zones]
        self.sel = ids.index(self._form_zone) if self._form_zone in ids else min(self.sel, len(ids) - 1)
        self.refresh_zone_list()
        self.load_zone_form()
        self._area_keys = None
        self.refresh_areas()
        self.show_settings()
        self.v_startup.set(self.cfg["start_with_windows"])
        self.v_nudge.set(self.cfg["beat_nudge_ms"])
        self.v_beat_motion.set(self.cfg["beat_motion"])
        self.v_auto.set(self.cfg["auto_update"])
        self.v_uhour.set(f"{self.cfg['update_hour']:02d}:00")
        apply_startup(self.cfg["start_with_windows"])
        self.schedule_save()

    def show_settings(self):
        """The Adjust and Settings tabs' values, from the settings."""
        for k in self.sv:
            self.sv[k].set(str(self.cfg[k]))
        for k, v in self.vars.items():
            v.set(self.cfg[k])
        self.v_dir.set(self.cfg["pan_dir"])
        self.v_fit.set(self.cfg["fit"])
        self.v_gray.set(self.cfg["grayscale"])
        self.v_fps.set(f"{self.cfg['fps']} fps")

    def refresh_link_ui(self):
        lk = self.link
        local = lk.state == "paired" and lk.mode == "local"
        if local and not self.local_bar.winfo_ismapped():
            self.local_label.configure(text="LOCAL: changes made on this PC. XI Booking's changes wait until you hand back.")
            self.local_bar.pack(fill="x", before=self.local_bar.master.winfo_children()[2])
        elif not local and self.local_bar.winfo_ismapped():
            self.local_bar.pack_forget()
        if self.engine.handed_over and not self.console_bar.winfo_ismapped():
            self.console_bar.pack(fill="x", before=self.console_bar.master.winfo_children()[2])
        elif not self.engine.handed_over and self.console_bar.winfo_ismapped():
            self.console_bar.pack_forget()
        code = lk.pair_code
        self.pair_code_label.configure(text=f"{code[:3]} {code[3:]}" if code else "")
        self.link_status.configure(text=lk.message or lk.summary())
        eng = self.engine
        bs = eng.beat_tracker.status()
        heard = f"Hearing deck {bs['deck']} at {bs['bpm']:g} BPM" if bs["heard"] else "Not hearing the DJ booth"
        problem = eng.beat_listener.problem if eng.beat_listener else ""
        self.beat_status.configure(text=f"{'ON' if eng.beat['on'] else 'Off'} · {heard}{(chr(10) + problem) if problem else ''}")
        self.connect_btn.configure(text="Connect again" if lk.state == "paired" else
                                   ("Cancel" if lk.state == "pairing" else "Connect"))
        self.unpair_btn.configure(state="normal" if lk.state == "paired" else "disabled")

    def link_connect(self):
        if self.link.state == "pairing":
            self.link.cancel_pairing()
            return
        url = self.v_burl.get().strip().rstrip("/")
        if not url.startswith("https://") and not url.startswith("http://localhost") and not url.startswith("http://127."):
            messagebox.showerror(APP, "The address should start with https://")
            return
        self.cfg["booking_url"] = url
        self.schedule_save()
        self.link.start_pairing()

    def link_unpair(self):
        if messagebox.askyesno(APP, "Disconnect from XI Booking? The lights keep their look; phones can't control them until you connect again."):
            self.link.unpair()
            self.schedule_save()
            self.refresh_scenes()

    def take_back(self):
        if messagebox.askyesno(APP, "Take the lights back? Stop the console first, or the two will fight."):
            self.link.apply_local({"kind": "takeBack"})
            self.schedule_save()

    def back_to_remote(self):
        self.link.go_remote()
        self.on_link_change()

    def toggle_zone_test(self):
        self.engine.test_zone = None if self.engine.test_zone == self.sel else self.sel
        self.engine.test_t = 0.0

    def toggle_startup(self):
        self.set_global("start_with_windows", self.v_startup.get())
        apply_startup(self.cfg["start_with_windows"])

    # zones
    def zone_label_text(self, i, z):
        u = core.zone_universes(z)
        rng = core.fmt_port(u[0]) + (f"–{core.fmt_port(u[-1])}" if len(u) > 1 else "")
        warn = "  ⚠" if core.zone_problems(z) else ""
        src = "  (from XI Booking)" if z.get("source") == "booking" else ""
        return f"{'●' if z['enabled'] else '○'} {i + 1}. {z['name']}  [{z['ip']} {rng}]{warn}{src}"

    def refresh_zone_list(self):
        self.zone_list.delete(0, "end")
        for i, z in enumerate(self.cfg["zones"]):
            self.zone_list.insert("end", self.zone_label_text(i, z))
        if 0 <= self.sel < len(self.cfg["zones"]):
            self.zone_list.selection_set(self.sel)

    def on_zone_select(self, _=None):
        s = self.zone_list.curselection()
        if s:
            self.sel = s[0]
            self.load_zone_form()
            self.load_look_form()

    def load_zone_form(self):
        self._loading_form = True
        self._form_zone = self.cfg["zones"][self.sel]["id"] if 0 <= self.sel < len(self.cfg["zones"]) else ""
        try:
            if not (0 <= self.sel < len(self.cfg["zones"])):
                for v, kind in self.zv.values():
                    v.set(False if kind == "bool" else "")
                for v in self.region_vars:
                    v.set("")
                self.zone_info.configure(text="")
                return
            z = self.cfg["zones"][self.sel]
            for k, (v, kind) in self.zv.items():
                v.set(z[k] if kind == "bool" else str(z[k]))
            for v, val in zip(self.region_vars, z["region"]):
                v.set(f"{val:.3f}")
            self.update_zone_info()
        finally:
            self._loading_form = False

    def on_zone_field(self):
        if self._loading_form or not (0 <= self.sel < len(self.cfg["zones"])):
            return
        z = dict(self.cfg["zones"][self.sel])
        try:
            for k, (v, kind) in self.zv.items():
                val = v.get()
                if kind == "int":
                    z[k] = int(val)
                elif kind == "float":
                    z[k] = float(val)
                elif kind == "bool":
                    z[k] = bool(val)
                else:
                    z[k] = val
            z["region"] = [float(v.get()) for v in self.region_vars]
        except (ValueError, tk.TclError):
            self.zone_info.configure(text="(finish typing a number…)")
            return  # half-typed number: keep the last good values live
        self.cfg["zones"][self.sel] = core.normalize_zone(z)
        self.zone_list.delete(self.sel)
        self.zone_list.insert(self.sel, self.zone_label_text(self.sel, self.cfg["zones"][self.sel]))
        self.zone_list.selection_set(self.sel)
        self.update_zone_info()
        self.refresh_areas()
        self.schedule_save()

    def update_zone_info(self):
        z = self.cfg["zones"][self.sel]
        u = core.zone_universes(z)
        n = len(z["layout"])
        lines = [f"{z['rows'] * z['cols']} pixels × {n} ch = {z['rows'] * z['cols'] * n} channels",
                 f"Universes (Net:Sub:Uni): {core.fmt_port(u[0])} → {core.fmt_port(u[-1])}  ({len(u)})"]
        if z["row_per_universe"]:
            lines.append(f"Each row uses ch {z['start_channel']}–{z['start_channel'] - 1 + z['cols'] * n}")
        probs = core.zone_problems(z)
        if probs:
            lines.append("⚠ " + "; ".join(probs) + " — zone not sent")
        self.zone_info.configure(text="\n".join(lines))

    def _select_new(self, i):
        self.sel = i
        self.engine.test_zone = None  # the test follows a line in the list, and the lines just moved
        self.refresh_zone_list()
        self.load_zone_form()
        self.refresh_areas()
        self.schedule_save()

    def zone_add(self):
        self.cfg["zones"].append(core.normalize_zone(dict(core.DEFAULT_ZONE, name=f"Zone {len(self.cfg['zones']) + 1}")))
        self._select_new(len(self.cfg["zones"]) - 1)

    def zone_dup(self):
        if 0 <= self.sel < len(self.cfg["zones"]):
            src = self.cfg["zones"][self.sel]
            # the copy is this PC's own zone, also when the original came from XI Booking (which would remove it again)
            z = dict(src, name=src["name"] + " copy", enabled=False, region=list(src["region"]), id=core.new_id(), source="")
            self.cfg["zones"].insert(self.sel + 1, z)
            self._select_new(self.sel + 1)

    def zone_del(self):
        if 0 <= self.sel < len(self.cfg["zones"]):
            if not messagebox.askyesno(APP, f"Delete zone '{self.cfg['zones'][self.sel]['name']}'?"):
                return
            self.engine.forget_zone(self.cfg["zones"].pop(self.sel)["id"])
            self._select_new(min(self.sel, len(self.cfg["zones"]) - 1))

    def zone_move(self, d):
        j = self.sel + d
        zs = self.cfg["zones"]
        if 0 <= self.sel < len(zs) and 0 <= j < len(zs):
            zs[self.sel], zs[j] = zs[j], zs[self.sel]
            self._select_new(j)

    def set_region(self, vals):
        if not (0 <= self.sel < len(self.cfg["zones"])):
            return
        self._loading_form = True
        for v, val in zip(self.region_vars, vals):
            v.set(f"{val:.3f}")
        self._loading_form = False
        self.on_zone_field()

    # region drag on preview
    def _norm(self, e):
        w, h = self._preview_size
        return min(max(e.x / w, 0), 1), min(max(e.y / h, 0), 1)

    def drag_start(self, e):
        if 0 <= self.sel < len(self.cfg["zones"]):
            self._drag = self._norm(e)

    def drag_move(self, e):
        if self._drag:
            self._apply_drag(self._drag, self._norm(e))

    def drag_end(self, e):
        if self._drag:
            self._apply_drag(self._drag, self._norm(e))
            self._drag = None

    def _apply_drag(self, a, b):
        x0, x1 = sorted((a[0], b[0]))
        y0, y1 = sorted((a[1], b[1]))
        if x1 - x0 >= 0.01 and y1 - y0 >= 0.01:
            self.set_region((x0, y0, x1 - x0, y1 - y0))

    def on_key(self, e):
        # an open drop-down arrives as a plain name (str), not a widget
        if isinstance(e.widget, (str, tk.Entry, ttk.Entry, ttk.Combobox, tk.Listbox)):
            return
        k = e.keysym.lower()
        if k == "space" and isinstance(e.widget, (ttk.Button, ttk.Checkbutton)):
            return  # space already presses the button that was clicked last
        if k == "space":
            self.toggle_pause()
        elif k == "n":
            self.engine.step(1)
        elif k == "p":
            self.engine.step(-1)
        elif k == "t":
            self.toggle_test()
        elif k == "b":
            self.toggle_blackout()

    # ------------------------------------------------------------ render ----
    def loop(self):
        now = time.perf_counter()
        dt = min(now - self._last, 0.25)
        self._last = now
        try:
            self.engine.tick(dt)
            self._fps_n += 1
            if now - self._fps_t >= 1.0:
                self.actual_fps = self._fps_n / (now - self._fps_t)
                self._fps_n, self._fps_t = 0, now
            if (self.v_preview.get() and now - self._last_draw >= 1 / PREVIEW_FPS
                    and self.root.state() != "iconic"):
                # preview is capped and skipped while minimised; output always runs at full rate
                self._last_draw = now
                self.draw()
        except Exception as e:  # never let a bad frame kill the show
            self.status.configure(text=f"Error: {e}")
        # fixed-rate schedule: never faster than the FPS setting, no drift
        period = 1.0 / min(self.cfg["fps"], core.MAX_FPS)
        self._next = max(self._next + period, time.perf_counter())
        self.root.after(max(1, math.ceil((self._next - time.perf_counter()) * 1000)), self.loop)

    def draw(self):
        eng, cfg = self.engine, self.cfg
        H, W = eng.canvas.shape[:2]
        pw = PREVIEW_W
        ph = max(1, int(pw * H / W))
        self._preview_size = (pw, ph)
        if eng.test_mode:
            view = np.full((ph, pw, 3), 25, np.uint8)
            cv2.putText(view, f"TEST PATTERN  ({eng.test_label})", (20, ph // 2), cv2.FONT_HERSHEY_SIMPLEX,
                        0.8, (200, 200, 200), 1, cv2.LINE_AA)
        else:
            view = cv2.resize(eng.preview_canvas(), (pw, ph), interpolation=cv2.INTER_AREA)
        for i, z in enumerate(cfg["zones"]):
            if (not z["enabled"] or z["look"]["mode"] != "follow") and i != self.sel:
                continue
            x, y, w, h = z["region"]
            col = ZONE_COLORS[i % len(ZONE_COLORS)]
            p0 = (int(x * pw), int(y * ph))
            p1 = (int((x + w) * pw) - 1, int((y + h) * ph) - 1)
            cv2.rectangle(view, p0, p1, col, 2 if i == self.sel else 1)
            cv2.putText(view, f"{i + 1}", (p0[0] + 4, p0[1] + 16), cv2.FONT_HERSHEY_SIMPLEX, 0.5, col, 1, cv2.LINE_AA)
        self._src_img = to_photo(view)
        self.src_label.configure(image=self._src_img)

        # selected zone drawn as bulbs
        zimg = np.full((40, pw, 3), 15, np.uint8)
        title = "No zone selected"
        if 0 <= self.sel < len(cfg["zones"]):
            z = cfg["zones"][self.sel]
            grid = eng.zone_grids[self.sel] if self.sel < len(eng.zone_grids) else None
            title = f"ZONE {self.sel + 1}: {z['name']}  —  {z['rows']} × {z['cols']}  {z['layout']}"
            if grid is None:
                title += "  (disabled)"
                grid = np.zeros((z["rows"], z["cols"], 3), np.uint8)
            zimg = self.bulbs(grid, z["layout"], pw)
        self.zone_title.configure(text=title)
        self._zone_img = to_photo(zimg)
        self.zone_label.configure(image=self._zone_img)

        flags = [f for f, on in (("PAUSED", eng.paused), ("BLACKOUT", eng.blackout)) if on]
        self.pause_btn.configure(text="Resume" if eng.paused else "Pause")
        self.bo_btn.configure(text="Blackout ON" if eng.blackout else "Blackout")
        self.test_btn.configure(text="Test pattern ON" if eng.test_mode else "Test pattern")
        live = sum(1 for z in cfg["zones"] if z["enabled"])
        net_err = ("   NET ERROR: " + "; ".join(f"{k} {v}" for k, v in eng.net.errors.items())) if eng.net.errors else ""
        self.fps_label.configure(text=f"actual {self.actual_fps:.0f}")
        boxes = [(ip, eng.nodes.status(ip)) for ip in eng.zone_ips()]
        quiet = [ip for ip, st in boxes if st == "not answering"]
        merging = eng.nodes.merging()
        if merging:
            where = "; ".join(f"{ip} on {', '.join(core.fmt_port(a) for a in addrs[:4])}{'…' if len(addrs) > 4 else ''}"
                              for ip, addrs in merging.items())
            box_txt = (f"⚠ TWO SENDERS: the box is mixing another Art-Net source in ({where}). "
                       "Close Resolume or any other copy of XI Pattern Master; this causes flicker.")
        elif not eng.nodes.ok:
            box_txt = "box health off (port 6454 busy)"
        elif quiet:
            box_txt = "NOT ANSWERING: " + ", ".join(quiet)
        elif any(st == "unknown" for _, st in boxes):
            box_txt = "checking Art-Net boxes…"
        else:
            box_txt = f"{sum(1 for _, st in boxes if st == 'answering')}/{len(boxes)} boxes answering"
        scene = eng.scene(cfg["current_scene"])
        scene_txt = f"   scene: {scene['name']}{' (changed)' if self.scene_changed() else ''}" if scene else ""
        if eng.test_zone is not None:
            flags.append(f"TESTING ZONE {eng.test_zone + 1}")
        if eng.handed_over:
            flags.append("HANDED OVER TO A CONSOLE (sending nothing)")
        if eng.autopilot:
            flags.append("AUTOPILOT")
        if eng.beat["on"]:
            flags.append("BEAT SYNC" + (" (pulsing)" if eng.beat_tracker.heard() else " (no beat heard)"))
        self.zone_test_btn.configure(text="Stop testing" if eng.test_zone == self.sel else "Test this zone")
        self.status.configure(text=(
            f"▶ {eng.current_name()}{scene_txt}   {' '.join(flags)}\n"
            f"{live} zone(s) live · {eng.packets_last_frame} universes/frame · "
            f"{self.actual_fps:.0f}/{cfg['fps']} fps · "
            f"bri {cfg['brightness']:.2f} · contrast {cfg['contrast']:.2f}{' · grayscale' if cfg['grayscale'] else ''}\n"
            f"{box_txt}{net_err}\n{self.link.summary()}"),
            fg="#ff6b6b" if merging else "#ccc")

    # ------------------------------------------------------------ updates ---
    def set_update_status(self, text):
        """Show the update status here and report it to XI Booking (Lighting → Setup)."""
        self.update_status.configure(text=text)
        self.link.update_message = text
        self.link.update_at = datetime.datetime.now(datetime.timezone.utc).isoformat()
        self.link._status_dirty = True

    def remote_update_check(self, request_id):
        """Someone pressed Check for update on XI Booking: same as the 8 AM check (installs if there's a new build)."""
        self.cfg["update_check_done"] = request_id
        self.save_now()  # so the request isn't run again after the update restarts the app
        if self._upd_busy:
            return
        if not xi_update.can_self_update():
            self.set_update_status("Asked from XI Booking, but updates only install in the Windows .exe.")
            return
        self.start_update_check(manual=False)

    def update_tick(self):
        """Every 30 s: run the daily check once the update hour has passed (catches up after a
        missed morning), retrying every 30 min if the PC was offline."""
        try:
            while True:
                self.handle_update_msg(*self._upd_q.get_nowait())
        except queue.Empty:
            pass
        now = datetime.datetime.now()
        due = (self.cfg["auto_update"] and not self._upd_busy and now.hour >= self.cfg["update_hour"]
               and self.cfg["last_update_check"] != now.date().isoformat() and time.monotonic() >= self._upd_retry_at)
        if due:
            self.start_update_check(manual=False)
        self.next_update_tick(30000 if not self._upd_busy else 500)

    def next_update_tick(self, ms):
        """One timer only: each check used to leave an extra one running for good."""
        self.root.after_cancel(self._upd_after)
        self._upd_after = self.root.after(ms, self.update_tick)

    def start_update_check(self, manual):
        if self._upd_busy:
            return
        self._upd_busy = True
        self.set_update_status("Checking for updates…")
        self.next_update_tick(500)

        def work():
            try:
                info = xi_update.check()
                self._upd_q.put(("checked", info, manual))
            except Exception as e:
                self._upd_q.put(("error", f"Update check failed: {e}", manual))
        threading.Thread(target=work, daemon=True).start()

    def update_checked_today(self):
        self._upd_tries = 0
        self.cfg["last_update_check"] = datetime.date.today().isoformat()
        self.schedule_save()

    def handle_update_msg(self, kind, payload, manual):
        if kind in ("error", "not installed"):
            self._upd_busy = False
            self._upd_retry_at = time.monotonic() + 1800
            again = "  (will retry in 30 min)"
            if kind == "not installed":  # a bad build or a poor connection: a few tries, not all day and night
                self._upd_tries += 1
                if self._upd_tries >= MAX_INSTALL_TRIES:
                    self.update_checked_today()
                    again = "  (will try again tomorrow)"
            self.set_update_status(payload + again if not manual else payload)
            return
        if kind == "checked":
            info = payload
            stamp = datetime.datetime.now().strftime("%H:%M")
            if not (xi_update.is_newer(info) and xi_update.can_self_update()):
                self.update_checked_today()
            if not xi_update.is_newer(info):
                self._upd_busy = False
                self.set_update_status(f"Up to date (checked {stamp}).")
                return
            if not xi_update.can_self_update():
                self._upd_busy = False
                self.set_update_status(f"New version {info['sha'][:7]} available. "
                                                  "Download it from the GitHub release page.")
                return
            if manual and not messagebox.askyesno(
                    APP, f"Version {info['sha'][:7]} is available.\n\nDownload, test and install it now? "
                         "The app will restart and resume what's playing."):
                self._upd_busy = False
                self.update_checked_today()
                self.set_update_status(f"Update {info['sha'][:7]} available (not installed).")
                return
            self.set_update_status(f"Downloading and testing {info['sha'][:7]}…")

            def work():
                try:
                    self._upd_q.put(("verified", xi_update.download_and_verify(info), manual))
                except Exception as e:
                    self._upd_q.put(("not installed", f"Update not installed: {e}", manual))
            threading.Thread(target=work, daemon=True).start()
            return
        if kind == "verified":
            self.update_checked_today()
            self.set_update_status("Installing update and restarting…")
            try:
                xi_update.install_and_restart(payload)
            except Exception as e:
                self._upd_busy = False
                self.set_update_status(f"Update not installed: {e}")
                return
            self.quit()

    def bulbs(self, grid, layout, max_w):
        """Draw a zone as round bulbs, vectorised (no per-bulb Python loop)."""
        rows, cols = grid.shape[:2]
        cell = max(3, min(28, max_w // cols, 260 // rows))
        key = (cell, rows, cols)
        if getattr(self, "_sprite_key", None) != key:  # build the bulb mask once per layout
            yy, xx = np.mgrid[0:cell, 0:cell] + 0.5
            d = np.hypot(xx - cell / 2, yy - cell / 2)
            disc = np.clip(cell * 0.42 - d + 0.5, 0, 1)  # anti-aliased disc
            m = np.tile(disc, (rows, cols))
            self._mask = cv2.merge([(m * 255).astype(np.uint8)] * 3)
            self._bg = cv2.merge([((1 - m) * 12).astype(np.uint8)] * 3)
            self._sprite_key = key
        if set(layout) <= set("LD0"):  # white-only bulbs: show brightness as white
            grid = cv2.cvtColor(cv2.cvtColor(np.ascontiguousarray(grid), cv2.COLOR_BGR2GRAY), cv2.COLOR_GRAY2BGR)
        big = cv2.resize(np.ascontiguousarray(grid), (cols * cell, rows * cell), interpolation=cv2.INTER_NEAREST)
        return cv2.add(cv2.multiply(big, self._mask, scale=1 / 255), self._bg)

    def quit(self):
        try:
            self.local.stop()
            self.link.push.stop()
        except Exception:
            pass
        try:
            self.engine.all_dark()
        finally:
            self.save_now()
            self.root.destroy()


def selftest():
    """Non-GUI check used by the build: imports, video decode, engine tick, Art-Net packet."""
    import tempfile
    d = tempfile.mkdtemp()
    clip = os.path.join(d, "t.mp4")
    vw = cv2.VideoWriter(clip, cv2.VideoWriter_fourcc(*"mp4v"), 30, (64, 32))
    for i in range(10):
        f = np.zeros((32, 64, 3), np.uint8)
        f[:, i * 6:i * 6 + 6] = 255
        vw.write(f)
    vw.release()
    cfg = core.normalize_config({"media_folder": d})
    cfg["zones"][0]["ip"] = "127.0.0.1"
    eng = core.Engine(cfg, d)
    for i, entry in enumerate(eng.playlist):  # every pattern renders
        eng.load(i)
        assert eng.source is not None, f"{entry}: {eng.error}"
        eng.tick(0.05)
    eng.load(eng.playlist.index(clip))
    assert eng.source is not None and eng.source.kind == "video", f"video decode failed: {eng.error}"
    for _ in range(5):
        eng.tick(0.05)
    assert eng.packets_last_frame == 12, eng.packets_last_frame
    assert int(eng.zone_grids[0].max()) > 0, "no pixel data"
    eng.nodes.close()
    core.core_selftest()
    core.show_selftest()
    xi_link.link_selftest()
    xi_link.show_selftest()
    xi_push.push_selftest()  # instant updates: a fake push service on localhost
    xi_local.local_selftest()  # the local backup page: binding, PIN and lockout, taps
    tk.Tcl()  # Tcl/Tk runtime bundled
    import certifi, os as _os, xi_update  # certificates bundled, so update checks don't rely on Windows' list
    assert _os.path.exists(certifi.where()), "certifi bundle missing"
    assert xi_update.https_context().cert_store_stats()["x509_ca"] > 100, "too few certificates loaded"
    assert xi_update.version_text()
    xi_update.update_selftest()  # a cut-short or changed download is never installed
    print("selftest ok")


def single_instance():
    """Return a handle while this is the only copy running, or None if another copy is.
    Windows: a named mutex (released automatically when the process exits, so the auto-updater's
    relaunch works). Elsewhere: an exclusive localhost port."""
    if sys.platform.startswith("win"):
        try:
            import ctypes
            k32 = ctypes.WinDLL("kernel32", use_last_error=True)
            k32.CreateMutexW.restype = ctypes.c_void_p
            h = k32.CreateMutexW(None, False, "Local\\XIPatternMaster")
            if ctypes.get_last_error() == 183:  # ERROR_ALREADY_EXISTS
                return None
            return h or True
        except Exception:
            return True
    import socket
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.bind(("127.0.0.1", 47391))
        s.listen(1)
        return s
    except OSError:
        s.close()
        return None


def main():
    if "--selftest" in sys.argv:
        selftest()
        return
    high_res_timer()
    lock = single_instance()
    if lock is None:
        root = tk.Tk()
        root.withdraw()
        messagebox.showwarning(APP, "XI Pattern Master is already running.\n\nTwo copies sending to the lights at "
                                    "once makes them flicker, so this one won't start. Use the window that's open "
                                    "(check the taskbar), or close it first.")
        root.destroy()
        return
    root = tk.Tk()
    App(root)
    root.mainloop()


if __name__ == "__main__":
    main()

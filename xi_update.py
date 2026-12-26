"""
XI Pattern Master — self-updater (Windows .exe builds).

The GitHub Actions build stamps xi_version.py with the commit SHA it was built
from and publishes XI-Pattern-Master-Windows.zip on the release tagged
"latest" (target_commitish = that SHA). The app compares its own BUILD_SHA to
the release's; if they differ it downloads the zip, extracts the exe to a temp
folder, runs `<new exe> --selftest`, and only if that passes hands off to a
small batch script that waits for this process to exit, backs up the current
exe as "<name>.previous.exe", copies the new one over it and relaunches.

Everything here is blocking; the app calls it from a background thread.
Running from source (not frozen) can check but never installs.
"""
import hashlib
import json
import os
import ssl
import subprocess
import sys
import tempfile
import urllib.request
import zipfile

REPO = "sophixi/xi-arcnet-pattern-master"
API_URL = f"https://api.github.com/repos/{REPO}/releases/tags/latest"
ASSET_NAME = "XI-Pattern-Master-Windows.zip"
EXE_NAME = "XI Pattern Master.exe"
CREATE_NO_WINDOW = 0x08000000
CREATE_NEW_PROCESS_GROUP = 0x00000200
CREATE_BREAKAWAY_FROM_JOB = 0x01000000

try:
    import xi_version
    BUILD_SHA = getattr(xi_version, "BUILD_SHA", "dev")
    BUILD_DATE = getattr(xi_version, "BUILD_DATE", "")
except ImportError:
    BUILD_SHA, BUILD_DATE = "dev", ""


def version_text():
    if BUILD_SHA == "dev":
        return "development (running from source)"
    return f"{BUILD_SHA[:7]}" + (f"  built {BUILD_DATE}" if BUILD_DATE else "")


_CTX = None


def https_context():
    """Certificates for web requests: Windows' own list plus certifi's.

    An offline show PC's Windows list can miss a root that GitHub uses (Windows only adds roots when its own
    browser-style checks ask for them), which made update checks fail with CERTIFICATE_VERIFY_FAILED (Dec 5).
    certifi ships Mozilla's list inside the exe, so checks no longer depend on what Windows happens to have."""
    global _CTX
    if _CTX is None:
        ctx = ssl.create_default_context()
        try:
            import certifi
            ctx.load_verify_locations(certifi.where())
        except Exception:
            pass
        _CTX = ctx
    return _CTX


def can_self_update():
    return bool(getattr(sys, "frozen", False)) and sys.platform.startswith("win") and BUILD_SHA != "dev"


def check(timeout=15):
    """Return dict(sha, url, size, published) for the latest release. Raises on network/API errors."""
    req = urllib.request.Request(API_URL, headers={"Accept": "application/vnd.github+json",
                                                   "User-Agent": "XI-Pattern-Master"})
    with urllib.request.urlopen(req, timeout=timeout, context=https_context()) as r:
        data = json.load(r)
    asset = next((a for a in data.get("assets", []) if a.get("name") == ASSET_NAME), None)
    if not asset:
        raise RuntimeError("latest release has no Windows build yet")
    return {"sha": data.get("target_commitish", ""), "url": asset["browser_download_url"],
            "size": asset.get("size", 0), "digest": asset.get("digest") or "", "published": data.get("published_at", "")}


def is_newer(info):
    return bool(info.get("sha")) and info["sha"] != BUILD_SHA


def check_download(path, info):
    """The zip must be the file GitHub lists on the release: same size and same SHA-256. Raises when it isn't."""
    if info.get("size") and os.path.getsize(path) != info["size"]:
        raise RuntimeError("the download was cut short; not installed")
    kind, _, want = str(info.get("digest") or "").partition(":")
    if kind != "sha256" or not want:
        return  # GitHub gave no checksum: the size check and the self-test still apply
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    if h.hexdigest() != want.lower():
        raise RuntimeError("the download doesn't match GitHub's checksum; not installed")


def update_selftest():
    """The download check: the right file passes; a cut-short or changed one is refused. Run by --selftest in CI."""
    with tempfile.TemporaryDirectory() as d:
        p = os.path.join(d, "x.zip")
        with open(p, "wb") as f:
            f.write(b"abc")
        good = "sha256:" + hashlib.sha256(b"abc").hexdigest()
        check_download(p, {"size": 3, "digest": good})
        check_download(p, {"size": 3, "digest": ""})
        for bad in ({"size": 4, "digest": good}, {"size": 3, "digest": "sha256:" + "0" * 64}):
            try:
                check_download(p, bad)
            except RuntimeError:
                continue
            raise AssertionError("a wrong download was accepted")
    print("update selftest ok")


def download_and_verify(info, timeout=60):
    """Download the release zip, extract the exe, run its self-test. Returns the new exe path."""
    d = tempfile.mkdtemp(prefix="xi_update_")
    zpath = os.path.join(d, ASSET_NAME)
    req = urllib.request.Request(info["url"], headers={"User-Agent": "XI-Pattern-Master"})
    with urllib.request.urlopen(req, timeout=timeout, context=https_context()) as r, open(zpath, "wb") as f:
        while True:
            chunk = r.read(1 << 16)
            if not chunk:
                break
            f.write(chunk)
    check_download(zpath, info)
    with zipfile.ZipFile(zpath) as z:
        member = next((n for n in z.namelist() if n.replace("\\", "/").endswith(EXE_NAME)), None)
        if not member:
            raise RuntimeError("downloaded zip has no exe")
        new_exe = z.extract(member, d)
    flags = CREATE_NO_WINDOW if sys.platform.startswith("win") else 0
    r = subprocess.run([new_exe, "--selftest"], timeout=180, creationflags=flags)
    if r.returncode != 0:
        raise RuntimeError(f"new version failed its self-test (exit {r.returncode}); not installed")
    return new_exe


def restart_env(env=None):
    """The environment for relaunching the exe. A one-file exe leaves variables naming its temporary
    folder; a relaunched copy that inherits them looks for that folder, which is gone once the old copy
    has closed, and stops with "Failed to load Python DLL"."""
    env = {k: v for k, v in (os.environ if env is None else env).items()
           if not k.upper().startswith(("_PYI_", "_MEIPASS"))}
    env["PYINSTALLER_RESET_ENVIRONMENT"] = "1"
    return env


def install_and_restart(new_exe, cur=None, pids=None, relaunch=True):
    """Hand off to a batch script that swaps the exe once we exit, then relaunches it.
    The caller must quit the app straight after this returns.
    (cur / pids / relaunch are overridable so the CI build can test the swap for real.)"""
    cur = cur or sys.executable
    bak = os.path.splitext(cur)[0] + ".previous.exe"
    if pids is None:
        pids = {os.getpid(), os.getppid()}  # one-file exes run as a bootloader parent + child
    wait = "\n".join(
        f':wait{p}\ntasklist /FI "PID eq {p}" /NH 2>nul | find " {p} " >nul\n'
        f'if not errorlevel 1 ( ping -n 2 127.0.0.1 >nul & goto wait{p} )' for p in pids)
    bat = os.path.join(os.path.dirname(new_exe), "apply_update.bat")
    with open(bat, "w", encoding="ascii", errors="replace") as f:
        f.write(f"""@echo off
{wait}
copy /Y "{cur}" "{bak}" >nul
set tries=0
:copy
copy /Y "{new_exe}" "{cur}" >nul
if not errorlevel 1 goto launch
set /a tries+=1
if %tries% GEQ 30 ( copy /Y "{bak}" "{cur}" >nul & goto launch )
ping -n 2 127.0.0.1 >nul
goto copy
:launch
{'start "" "' + cur + '"' if relaunch else 'echo done> "' + cur + '.swapped"'}
""")
    # Hidden console (so ping/tasklist don't flash windows), own process group, and break away
    # from any job object so the script survives this process exiting.
    base = CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP
    for flags in (base | CREATE_BREAKAWAY_FROM_JOB, base):
        try:
            subprocess.Popen(["cmd", "/c", bat], creationflags=flags, close_fds=True,
                             cwd=os.path.dirname(cur), env=restart_env())
            return
        except OSError:
            continue
    raise RuntimeError("could not start the update script")

"""CI check (Windows only): the self-update batch script waits for the running process
to exit, backs up the current exe, and swaps in the new one."""
import os
import shutil
import subprocess
import sys
import tempfile
import time

import xi_update

d = tempfile.mkdtemp()
cur = os.path.join(d, "XI Pattern Master.exe")
newdir = os.path.join(d, "new")
os.makedirs(newdir)
new = os.path.join(newdir, "XI Pattern Master.exe")
shutil.copy(sys.argv[1], cur)  # the freshly built exe plays the "old" version
with open(new, "wb") as f:     # "new" version: different bytes
    f.write(b"NEW-BUILD" * 1000)
old_bytes = open(cur, "rb").read()

holder = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(5)"])  # stands in for the running app
t0 = time.time()
xi_update.install_and_restart(new, cur=cur, pids={holder.pid}, relaunch=False)
deadline = time.time() + 60
while not os.path.exists(cur + ".swapped") and time.time() < deadline:
    time.sleep(0.5)
waited = time.time() - t0
assert os.path.exists(cur + ".swapped"), "update script never finished"
assert holder.poll() is not None and waited >= 4.5, f"swapped before the app exited ({waited:.1f}s)"
assert open(cur, "rb").read() == open(new, "rb").read(), "exe was not replaced"
bak = os.path.join(d, "XI Pattern Master.previous.exe")
assert open(bak, "rb").read() == old_bytes, "backup of the old exe missing"
print(f"update swap ok (waited {waited:.1f}s for the app to exit)")

# The relaunch: with the variables a running copy leaves behind, naming a temporary folder that is gone,
# the exe must still start. (Without restart_env it stops with "Failed to load Python DLL".)
exe = os.path.abspath(sys.argv[1])
left_behind = dict(os.environ, _PYI_ARCHIVE_FILE=exe, _PYI_PARENT_PROCESS_LEVEL="1",
                   _PYI_APPLICATION_HOME_DIR=os.path.join(d, "gone"))
r = subprocess.run([exe, "--selftest"], env=xi_update.restart_env(left_behind), timeout=180)
assert r.returncode == 0, f"the relaunched exe did not start (exit {r.returncode})"
print("relaunch ok")

# The whole thing for real: the update script, run with those variables left behind, reopens the app's window.
# A running one-file exe is two processes (starter and app); one that stopped on an error box is only one.
d2 = tempfile.mkdtemp()
cur2 = os.path.join(d2, "XI Reopen Test.exe")
os.makedirs(os.path.join(d2, "new"))
new2 = os.path.join(d2, "new", "XI Pattern Master.exe")
shutil.copy(exe, cur2)
shutil.copy(exe, new2)
with open(os.path.join(d2, "xi_config.json"), "w", encoding="utf-8") as f:
    f.write('{"auto_update": false}')  # this copy must not go looking for updates


def running():
    out = subprocess.run(["tasklist", "/FI", "IMAGENAME eq XI Reopen Test.exe", "/NH"], capture_output=True, text=True).stdout
    return out.count("XI Reopen Test")


holder = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(2)"])
os.environ.update(_PYI_ARCHIVE_FILE=cur2, _PYI_PARENT_PROCESS_LEVEL="1", _PYI_APPLICATION_HOME_DIR=os.path.join(d2, "gone"))
xi_update.install_and_restart(new2, cur=cur2, pids={holder.pid})
deadline = time.time() + 60
while running() < 2 and time.time() < deadline:
    time.sleep(1)
time.sleep(5)  # and it stays open
n = running()
subprocess.run(["taskkill", "/F", "/IM", "XI Reopen Test.exe"], capture_output=True)
assert n >= 2, f"the app did not reopen after the update ({n} processes)"
print("reopen ok")

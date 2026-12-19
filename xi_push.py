"""
XI Pattern Master: instant updates from XI Booking (Dec 18).

XI Booking publishes {"v": <state version>} on the venue's private channel of a hosted realtime service (Pusher
Channels) every time the lights change. This module keeps one websocket open to that service and calls
`on_change(v)` when a message arrives; the link (xi_link.py) then runs its normal authenticated sync straight away.

The service only ever carries a version number: no scenes, no keys. The payload still comes only from XI Booking.
Polling every 10 seconds carries on underneath, so if this can't connect nothing is lost but speed. It never raises
into the engine: problems only show as "Instant updates: off".

Runs on its own thread. Started by `configure(info)` when XI Booking's sync carries `push`
({provider, key, cluster, channel}), stopped by `configure(None)` when it doesn't.
"""
import datetime
import json
import threading
import time

try:
    import websocket  # websocket-client (pure Python; bundled by PyInstaller)
except ImportError:  # pragma: no cover - only when running from source without it installed
    websocket = None

PROVIDER = "pusher"
EVENT = "change"
BACKOFF = [1, 2, 5, 10, 30]
PONG_WAIT = 30.0


def _iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).isoformat() if t else ""


def default_url(info):
    return (f"wss://ws-{info['cluster']}.pusher.com:443/app/{info['key']}"
            "?protocol=7&client=xi-pattern-master&version=1.0&flash=false")


def valid_info(info):
    """Only a well-formed push field from XI Booking is used; anything else means off."""
    if not isinstance(info, dict) or info.get("provider") != PROVIDER:
        return None
    key, cluster, channel = str(info.get("key") or ""), str(info.get("cluster") or ""), str(info.get("channel") or "")
    if not (key.isalnum() and 8 <= len(key) <= 64):
        return None
    if not (cluster and len(cluster) <= 20 and all(c.isalnum() or c == "-" for c in cluster)):
        return None
    if not channel.startswith("private-xi-lighting-") or len(channel) > 164:
        return None
    return {"provider": PROVIDER, "key": key, "cluster": cluster, "channel": channel}


class Push:
    """One connection to the push service. `auth(socket_id, channel)` returns the signed "key:signature" from XI
    Booking (or raises); `on_change(v)` is called from this thread for every message (keep it quick and thread-safe)."""

    def __init__(self, auth, on_change, connect=None, url_for=default_url, clock=time.time, sleep=None):
        self.auth = auth
        self.on_change = on_change
        self._connect = connect or (websocket.create_connection if websocket else None)
        self.url_for = url_for
        self.clock = clock
        self.info = None
        self.connected = False
        self.since = 0.0
        self.problem = ""
        self.messages = 0
        self._gen = 0
        self._lock = threading.Lock()
        self._ws = None
        self._stop = threading.Event()
        self._sleep = sleep or self._stop.wait

    # ---------------------------------------------------------------- control (any thread) ----
    def configure(self, info):
        """Start, keep or stop, to match XI Booking's `push` field. The same settings again change nothing."""
        info = valid_info(info)
        with self._lock:
            if info == self.info:
                return
            self.info = info
            self._gen += 1
            gen = self._gen
            ws, self._ws = self._ws, None
        self._close(ws)
        self.connected = False
        if info and self._connect:
            threading.Thread(target=self._run, args=(gen, info), daemon=True, name="xi-push").start()
        elif info:
            self.problem = "websocket-client isn't installed"

    def stop(self):
        self.configure(None)

    def status(self):
        return {"connected": bool(self.connected), "since": _iso(self.since) if self.connected else ""}

    def _current(self, gen):
        return gen == self._gen

    @staticmethod
    def _close(ws):
        if ws is not None:
            try:
                ws.shutdown()  # no closing handshake: it must never hold up the caller or the lights
            except Exception:
                pass

    # ---------------------------------------------------------------- the connection (its own thread) ----
    def _run(self, gen, info):
        tries = 0
        while self._current(gen):
            try:
                self._session(gen, info)
                tries = 0  # a clean end (the service closed it): reconnect straight away
            except Exception as e:  # network down, service error, bad auth: shown as off, tried again
                self.problem = f"{type(e).__name__}: {e}"[:200]
            self.connected = False
            if not self._current(gen):
                return
            wait = BACKOFF[min(tries, len(BACKOFF) - 1)]
            tries += 1
            if self._sleep(wait) and not self._current(gen):
                return

    def _session(self, gen, info):
        ws = self._connect(self.url_for(info), timeout=10)
        with self._lock:
            if not self._current(gen):
                self._close(ws)
                return
            self._ws = ws
        try:
            activity = 120.0
            pinged_at = 0.0
            while self._current(gen):
                try:
                    raw = ws.recv()
                except Exception as e:
                    if type(e).__name__ != "WebSocketTimeoutException":
                        raise
                    # quiet for the activity timeout: ping, and give up if nothing comes back
                    if pinged_at and self.clock() - pinged_at > PONG_WAIT:
                        raise ConnectionError("no reply to ping")
                    pinged_at = self.clock()
                    ws.send(json.dumps({"event": "pusher:ping", "data": {}}))
                    ws.settimeout(PONG_WAIT)
                    continue
                if not raw:
                    return
                pinged_at = 0.0
                msg = json.loads(raw)
                event = msg.get("event")
                data = msg.get("data")
                if isinstance(data, str):
                    try:
                        data = json.loads(data)
                    except ValueError:
                        data = {}
                data = data if isinstance(data, dict) else {}
                if event == "pusher:connection_established":
                    activity = float(data.get("activity_timeout") or 120)
                    ws.settimeout(activity)
                    sig = self.auth(str(data.get("socket_id") or ""), info["channel"])
                    ws.send(json.dumps({"event": "pusher:subscribe", "data": {"channel": info["channel"], "auth": sig}}))
                elif event == "pusher_internal:subscription_succeeded":
                    self.connected = True
                    self.since = self.clock()
                    self.problem = ""
                    ws.settimeout(activity)
                elif event == "pusher:ping":
                    ws.send(json.dumps({"event": "pusher:pong", "data": {}}))
                elif event == "pusher:pong":
                    ws.settimeout(activity)
                elif event == "pusher:error":
                    raise ConnectionError(f"push service: {data.get('message') or data.get('code')}")
                elif event == EVENT and msg.get("channel") == info["channel"]:
                    try:
                        v = int(data.get("v"))
                    except (TypeError, ValueError):
                        continue
                    self.messages += 1
                    self.on_change(v)
        finally:
            with self._lock:
                if self._ws is ws:
                    self._ws = None
            self._close(ws)
            self.connected = False


def push_selftest():
    """A fake push service on localhost: a message triggers a fetch; a dropped connection reconnects (polling carries
    on meanwhile); no `push` field starts nothing. Run by --selftest in CI."""
    import base64
    import hashlib
    import socket
    import struct

    if websocket is None:
        raise AssertionError("websocket-client must be bundled for instant updates")

    class FakeService:
        """Just enough of a websocket server for the Pusher protocol, one client at a time."""

        def __init__(self):
            self.srv = socket.socket()
            self.srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            self.srv.bind(("127.0.0.1", 0))
            self.srv.listen(4)
            self.port = self.srv.getsockname()[1]
            self.conn = None
            self.got = []
            self.accepts = 0
            threading.Thread(target=self._accept, daemon=True).start()

        def _accept(self):
            while True:
                try:
                    c, _ = self.srv.accept()
                except OSError:
                    return
                req = b""
                while b"\r\n\r\n" not in req:
                    req += c.recv(4096)
                key = [ln.split(b":", 1)[1].strip() for ln in req.split(b"\r\n") if ln.lower().startswith(b"sec-websocket-key")][0]
                acc = base64.b64encode(hashlib.sha1(key + b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest())
                c.sendall(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                          b"Sec-WebSocket-Accept: " + acc + b"\r\n\r\n")
                self.conn = c
                self.accepts += 1
                self.send({"event": "pusher:connection_established", "data": json.dumps({"socket_id": "123.456", "activity_timeout": 120})})
                threading.Thread(target=self._read, args=(c,), daemon=True).start()

        def _read(self, c):
            try:
                while True:
                    h = c.recv(2)
                    if len(h) < 2:
                        return
                    n = h[1] & 0x7F
                    if n == 126:
                        n = struct.unpack(">H", c.recv(2))[0]
                    elif n == 127:
                        n = struct.unpack(">Q", c.recv(8))[0]
                    mask = c.recv(4)
                    body = b""
                    while len(body) < n:
                        body += c.recv(n - len(body))
                    body = bytes(b ^ mask[i % 4] for i, b in enumerate(body))
                    if h[0] & 0x0F == 1:
                        self.got.append(json.loads(body))
            except OSError:
                return

        def send(self, obj):
            data = json.dumps(obj).encode()
            head = bytes([0x81, len(data)]) if len(data) < 126 else bytes([0x81, 126]) + struct.pack(">H", len(data))
            self.conn.sendall(head + data)

        def drop(self):
            try:
                self.conn.shutdown(socket.SHUT_RDWR)
                self.conn.close()
            except OSError:
                pass

    def wait(cond, secs=5.0):
        end = time.time() + secs
        while time.time() < end:
            if cond():
                return True
            time.sleep(0.02)
        return False

    svc = FakeService()
    changes = []
    auths = []

    def auth(socket_id, channel):
        auths.append((socket_id, channel))
        return "key123456:sig"

    info = {"provider": "pusher", "key": "key123456", "cluster": "us3", "channel": "private-xi-lighting-xi"}
    p = Push(auth, changes.append, url_for=lambda i: f"ws://127.0.0.1:{svc.port}/app/{i['key']}?protocol=7", sleep=lambda s: time.sleep(0.05))

    # nothing starts without a push field (or with a bad one)
    p.configure(None)
    p.configure({"provider": "other", "key": "x"})
    assert p.info is None and not wait(lambda: svc.accepts, 0.3), "no push field: nothing starts"

    # connects, asks XI Booking to sign its channel, subscribes
    p.configure(info)
    assert wait(lambda: any(m.get("event") == "pusher:subscribe" for m in svc.got)), svc.got
    sub = [m for m in svc.got if m.get("event") == "pusher:subscribe"][0]
    assert sub["data"] == {"channel": "private-xi-lighting-xi", "auth": "key123456:sig"} and auths == [("123.456", "private-xi-lighting-xi")]
    svc.send({"event": "pusher_internal:subscription_succeeded", "channel": info["channel"], "data": "{}"})
    assert wait(lambda: p.connected) and p.status()["connected"] and p.status()["since"]

    # a message is a version number; other channels and junk are ignored; pings are answered
    svc.send({"event": "change", "channel": "private-xi-lighting-other", "data": json.dumps({"v": 99})})
    svc.send({"event": "change", "channel": info["channel"], "data": "not json"})
    svc.send({"event": "pusher:ping", "data": "{}"})
    svc.send({"event": "change", "channel": info["channel"], "data": json.dumps({"v": 42})})
    assert wait(lambda: changes == [42]), changes
    assert wait(lambda: any(m.get("event") == "pusher:pong" for m in svc.got))

    # the same settings again keep the connection
    p.configure(dict(info))
    time.sleep(0.1)
    assert svc.accepts == 1 and p.connected

    # a dropped connection shows as off, then reconnects by itself
    svc.drop()
    assert wait(lambda: not p.connected)
    assert wait(lambda: svc.accepts == 2), "reconnects after a drop"
    svc.send({"event": "pusher_internal:subscription_succeeded", "channel": info["channel"], "data": "{}"})
    assert wait(lambda: p.connected)
    svc.send({"event": "change", "channel": info["channel"], "data": json.dumps({"v": 43})})
    assert wait(lambda: changes == [42, 43]), changes

    # XI Booking stops sending push: it stops
    p.configure(None)
    assert wait(lambda: not p.connected) and p.info is None
    svc.srv.close()
    print("push selftest ok")


if __name__ == "__main__":
    push_selftest()

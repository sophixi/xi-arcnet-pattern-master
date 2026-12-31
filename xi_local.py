"""
XI Pattern Master: the local backup page (Dec 18).

When the internet is down (or XI Booking can't reach this PC), staff phones on the staff Wi-Fi open this PC's own
small page: the scene grid, quick colours, the master dimmer and blackout. No setup screens.

- Listens only on the PC's Wi-Fi address, port 8787: never the Art-Net port (`bind_ip`, the 2.x network), never all
  addresses. Off until a PIN is set in XI Booking (Lighting → Setup), which syncs a salted hash here (never the PIN).
- A phone types the PIN once and keeps a session cookie for 12 hours. Too many wrong PINs lock the page for a few
  minutes.
- A tap goes into a queue; the Tk thread applies it (xi_link.Link.apply_local), so the engine is never touched from
  the server's thread. The link then reports it to XI Booking, which records it when it can (last change wins).
- The page is one self-contained HTML file kept in this module, so it ships inside the exe.

Windows needs one inbound firewall rule for TCP 8787 on the Wi-Fi (private) network profile only.
"""
import hashlib
import hmac
import ipaddress
import json
import queue
import secrets
import socket
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = 8787
SESSION_SECONDS = 12 * 3600
MAX_WRONG = 5
LOCK_SECONDS = 180
COOKIE = "xi_local"


def pin_hash(salt, pin):
    """The same as XI Booking's localPinHash: sha256(salt + ":" + pin), hex."""
    return hashlib.sha256(f"{salt}:{pin}".encode()).hexdigest()


def wifi_address(art_net_ip=""):
    """The address this PC reaches the internet from (the Wi-Fi; the Art-Net port has no gateway). Only a private
    address that isn't the Art-Net one or on the 2.x network. "" when there isn't one."""
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.connect(("8.8.8.8", 53))  # UDP: nothing is sent, it only picks the outgoing interface
        ip = s.getsockname()[0]
    except OSError:
        return ""
    finally:
        s.close()
    return ip if usable_address(ip, art_net_ip) else ""


def usable_address(ip, art_net_ip=""):
    try:
        a = ipaddress.ip_address(ip)
    except ValueError:
        return False
    if a.version != 4 or not a.is_private or a.is_loopback or ip == art_net_ip:
        return False
    return not ipaddress.ip_address(ip) in ipaddress.ip_network("2.0.0.0/8")


class LocalServer:
    """The page's server. `snapshot()` (any thread) returns what the page shows; taps land in `taps`."""

    def __init__(self, snapshot, clock=time.time):
        self.snapshot = snapshot
        self.clock = clock
        self.taps = queue.Queue()
        self.pin = None           # {"salt", "pinHash"} from XI Booking, or None = off
        self.address = ""
        self._httpd = None
        self._sessions = {}       # token -> expires
        self._wrong = 0
        self._locked_until = 0.0
        self._lock = threading.Lock()
        self.problem = ""

    @property
    def url(self):
        return f"http://{self.address}:{self._httpd.server_address[1]}" if self._httpd else ""

    def configure(self, pin, address, port=PORT):
        """Listen on `address` while a PIN is set; stop otherwise. The same settings again change nothing."""
        pin = pin if isinstance(pin, dict) and pin.get("salt") and pin.get("pinHash") else None
        if pin != self.pin:
            with self._lock:
                self._sessions.clear()  # a new PIN signs every phone out
            self.pin = pin
        want = address if pin and address else ""
        if self._httpd and want == self.address:
            return
        self.stop()
        if not want:
            return
        try:
            httpd = ThreadingHTTPServer((want, port), _handler(self))
        except OSError as e:
            self.problem = f"Can't listen on {want}:{port} ({e.strerror or e})"
            return
        httpd.daemon_threads = True
        self._httpd = httpd
        self.address = want
        self.problem = ""
        threading.Thread(target=httpd.serve_forever, kwargs={"poll_interval": 0.5}, daemon=True, name="xi-local").start()

    def stop(self):
        httpd, self._httpd, self.address = self._httpd, None, ""
        if httpd:
            httpd.shutdown()
            httpd.server_close()

    # ---------------------------------------------------------------- sign-in ----
    def check_pin(self, pin):
        """Returns (ok, message, token)."""
        now = self.clock()
        with self._lock:
            if now < self._locked_until:
                return False, f"Too many wrong PINs. Try again in {int(self._locked_until - now) // 60 + 1} minutes.", ""
            p = self.pin
            good = bool(p) and hmac.compare_digest(pin_hash(p["salt"], str(pin)), str(p["pinHash"]))
            if not good:
                self._wrong += 1
                if self._wrong >= MAX_WRONG:
                    self._wrong = 0
                    self._locked_until = now + LOCK_SECONDS
                    return False, "Too many wrong PINs. The page is locked for a few minutes.", ""
                return False, "That PIN isn't right.", ""
            self._wrong = 0
            token = secrets.token_urlsafe(24)
            self._sessions = {k: v for k, v in self._sessions.items() if v > now}
            self._sessions[token] = now + SESSION_SECONDS
            return True, "", token

    def signed_in(self, token):
        with self._lock:
            exp = self._sessions.get(token or "")
            return bool(exp and exp > self.clock())


def _cookie_token(header):
    for part in (header or "").split(";"):
        k, _, v = part.strip().partition("=")
        if k == COOKIE:
            return v
    return ""


def _handler(server):
    class Handler(BaseHTTPRequestHandler):
        server_version = "XI"
        timeout = 15  # a phone that stops half-way through a request doesn't hold its connection open
        sys_version = ""

        def log_message(self, *args):  # no console noise
            pass

        def _send(self, code, body, ctype="application/json", extra=None):
            data = body if isinstance(body, bytes) else (json.dumps(body) if ctype == "application/json" else body).encode()
            self.send_response(code)
            self.send_header("Content-Type", f"{ctype}; charset=utf-8")
            self.send_header("Content-Length", str(len(data)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Frame-Options", "DENY")
            self.send_header("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'")
            for k, v in (extra or {}).items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(data)

        def _body(self):
            try:
                n = int(self.headers.get("Content-Length") or 0)
            except ValueError:
                return None
            if not 0 <= n <= 4096:
                return None
            try:
                v = json.loads(self.rfile.read(n) or b"{}")
            except ValueError:
                return None
            return v if isinstance(v, dict) else None

        def _authed(self):
            return server.signed_in(_cookie_token(self.headers.get("Cookie")))

        def do_GET(self):
            if self.path == "/":
                return self._send(200, PAGE, "text/html")
            if self.path == "/state":
                if not self._authed():
                    return self._send(401, {"signIn": True})
                return self._send(200, server.snapshot())
            self._send(404, {"error": "Not here"})

        def do_POST(self):
            # only the page's own fetch() calls: JSON with our header (a form on another site can't send either)
            if self.headers.get("X-XI") != "1" or not (self.headers.get("Content-Type") or "").startswith("application/json"):
                return self._send(403, {"error": "Not allowed"})
            body = self._body()
            if body is None:
                return self._send(400, {"error": "Bad request"})
            if self.path == "/login":
                ok, msg, token = server.check_pin(str(body.get("pin") or "")[:12])
                if not ok:
                    return self._send(403, {"error": msg})
                return self._send(200, {"ok": True}, extra={"Set-Cookie": f"{COOKIE}={token}; Max-Age={SESSION_SECONDS}; Path=/; HttpOnly; SameSite=Strict"})
            if self.path == "/tap":
                if not self._authed():
                    return self._send(401, {"signIn": True})
                what = read_tap(body)
                if not what:
                    return self._send(400, {"error": "Tap a scene or a colour"})
                server.taps.put(what)
                return self._send(200, {"ok": True})
            self._send(404, {"error": "Not here"})

    return Handler


def read_tap(body):
    """A tap from the page, checked: the same shapes XI Booking reads (src/lib/lighting-quick.ts readLocalWhat)."""
    kind = body.get("kind")
    if kind == "scene" and isinstance(body.get("sceneId"), str) and len(body["sceneId"]) <= 40:
        return {"kind": "scene", "sceneId": body["sceneId"], "snap": body.get("snap") is True}
    if kind == "colour" and isinstance(body.get("name"), str):
        return {"kind": "colour", "name": body["name"][:40], "target": str(body.get("target") or "*")[:40]}
    if kind in ("back", "takeBack"):
        return {"kind": kind}
    if kind == "master":
        try:
            return {"kind": "master", "level": int(max(0, min(100, round(float(body.get("level"))))))}
        except (TypeError, ValueError):
            return None
    if kind == "blackout":
        return {"kind": "blackout", "on": body.get("on") is True}
    return None


PAGE = """<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Lights (local)</title>
<style>
body{font-family:system-ui,sans-serif;margin:0;background:#0c0a09;color:#fafaf9}
main{max-width:900px;margin:0 auto;padding:16px}
h1{font-size:22px;margin:0 0 4px}p{color:#a8a29e;font-size:14px;margin:4px 0 12px}
.grid{display:grid;grid-template-columns:repeat(2,1fr);gap:10px}
@media(min-width:640px){.grid{grid-template-columns:repeat(4,1fr)}}
.colours{display:grid;grid-template-columns:repeat(4,1fr);gap:8px;margin-bottom:14px}
@media(min-width:640px){.colours{grid-template-columns:repeat(8,1fr)}}
button{font:inherit;border-radius:12px;border:2px solid #44403c;background:#1c1917;color:#fafaf9;min-height:56px;padding:8px;cursor:pointer}
.scene{min-height:88px;text-align:left;display:flex;flex-direction:column;justify-content:space-between}
.scene .sw{height:10px;border-radius:9px;width:100%}.scene b{font-size:16px}
.on{border-color:#a78bfa;box-shadow:0 0 0 2px #a78bfa}
.row{display:flex;gap:10px;align-items:center;flex-wrap:wrap;margin:10px 0}
input[type=password],input[type=number]{font:inherit;font-size:22px;letter-spacing:6px;padding:10px;border-radius:10px;border:2px solid #44403c;background:#1c1917;color:#fafaf9;width:160px}
select{font:inherit;padding:8px;border-radius:8px;background:#1c1917;color:#fafaf9;border:2px solid #44403c}
input[type=range]{width:220px}.danger{border-color:#dc2626;color:#fecaca}
#msg{min-height:20px;color:#fca5a5}.ok{color:#86efac!important}
</style></head><body><main>
<h1>Lights</h1><p>The lighting PC's own page, for when the internet is down.</p>
<div id="login" hidden><p>Type the local PIN.</p><div class="row"><input id="pin" type="password" inputmode="numeric" autocomplete="off" maxlength="6"><button id="go">Open</button></div></div>
<div id="app" hidden>
<div class="row" id="handed" hidden><p>A console is running the lights. Nothing here reaches them until you take them back.</p><button id="takeback" class="danger">Take the lights back</button></div>
<div class="row"><label><input type="checkbox" id="snap"> Snap (0.3 s)</label>
<span>Quick colours on <select id="target"></select></span></div>
<div class="colours" id="colours"></div>
<div class="grid" id="scenes"></div>
<div class="row"><span>Master</span><input type="range" id="master" min="0" max="100"><span id="mv"></span>
<button id="blackout" class="danger">Blackout</button></div>
</div>
<p id="msg" role="status"></p>
</main><script>
var $=function(id){return document.getElementById(id)},S=null;
function msg(t,ok){$("msg").textContent=t||"";$("msg").className=ok?"ok":""}
function post(path,body){return fetch(path,{method:"POST",headers:{"Content-Type":"application/json","X-XI":"1"},body:JSON.stringify(body),credentials:"same-origin"}).then(function(r){return r.json().then(function(j){if(r.status==401){show(false)}if(!r.ok)throw new Error(j.error||"Didn't work");return j})})}
function show(signed){$("login").hidden=signed;$("app").hidden=!signed}
function tap(body,label){msg("Sending…",true);post("/tap",body).then(function(){msg(label+" is on the lights.",true);setTimeout(load,400)}).catch(function(e){msg(e.message)})}
function el(tag,cls,text){var e=document.createElement(tag);if(cls)e.className=cls;if(text)e.textContent=text;return e}
function render(){
 var sc=$("scenes");sc.innerHTML="";
 S.scenes.forEach(function(s){var b=el("button","scene"+(s.id===S.current&&!S.quick?" on":""));var sw=el("span","sw");sw.style.background=s.swatch;b.appendChild(sw);b.appendChild(el("b","",s.name));
  b.onclick=function(){if(s.strobe&&!confirm("This scene flashes. Play it anyway?"))return;tap({kind:"scene",sceneId:s.id,snap:$("snap").checked},s.name)};sc.appendChild(b)});
 var co=$("colours");co.innerHTML="";
 S.colours.forEach(function(c){var b=el("button",S.quick===c.name?"on":"",c.name);b.style.background=c.color;b.style.color=(c.name=="Blue"||c.name=="Purple")?"#fff":"#1c1917";b.onclick=function(){tap({kind:"colour",name:c.name,target:$("target").value},c.name)};co.appendChild(b)});
 var back=el("button","","Back to scene");back.onclick=function(){tap({kind:"back"},"The scene")};co.appendChild(back);
 var t=$("target");if(!t.options.length){S.targets.forEach(function(x){var o=el("option","",x==="*"?"Whole room":x);o.value=x;t.appendChild(o)});t.value=S.target}
 $("master").value=S.master;$("mv").textContent=S.master+"%";
 $("handed").hidden=!S.handedOver;
 $("blackout").textContent=S.blackout?"End blackout":"Blackout";
}
function load(){fetch("/state",{credentials:"same-origin"}).then(function(r){if(r.status==401){show(false);return null}return r.json()}).then(function(j){if(!j)return;S=j;show(true);render()}).catch(function(){msg("Can't reach the lighting PC. Check you're on the staff Wi-Fi.")})}
$("go").onclick=function(){post("/login",{pin:$("pin").value}).then(function(){$("pin").value="";msg("");load()}).catch(function(e){msg(e.message)})};
$("pin").onkeydown=function(e){if(e.key==="Enter")$("go").click()};
$("master").onchange=function(){tap({kind:"master",level:Number($("master").value)},"Master "+$("master").value+"%")};
$("master").oninput=function(){$("mv").textContent=$("master").value+"%"};
$("takeback").onclick=function(){if(confirm("Take the lights back? Stop the console first, or the two will fight."))tap({kind:"takeBack"},"The lights")};
$("blackout").onclick=function(){var on=!S.blackout;if(on&&!confirm("Black out every light in the room?"))return;tap({kind:"blackout",on:on},on?"Blackout":"The lights")};
load();setInterval(function(){if(!$("app").hidden)load()},5000);
</script></body></html>
"""


def local_selftest():
    """Binds only to the given address; a wrong PIN is refused and lockout works; a scene tap reaches the queue (the
    link applies it, see link_selftest); with no PIN nothing listens. Run by --selftest in CI."""
    import http.client

    clock = [1000.0]
    snap = {"scenes": [{"id": "s1", "name": "Blue", "swatch": "#0000ff", "strobe": False}], "current": "", "quick": None,
            "colours": [{"name": "Blue", "color": "#0010ff"}], "targets": ["Stage", "*"], "target": "Stage", "master": 100, "blackout": False}
    srv = LocalServer(lambda: snap, clock=lambda: clock[0])

    def free_port():
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        p = s.getsockname()[1]
        s.close()
        return p

    port = free_port()
    # off until a PIN is set: nothing listens
    srv.configure(None, "127.0.0.1", port)
    assert not srv.url
    try:
        socket.create_connection(("127.0.0.1", port), timeout=0.5).close()
        raise AssertionError("nothing should listen without a PIN")
    except OSError:
        pass

    pin = {"salt": "abc", "pinHash": pin_hash("abc", "4321")}
    srv.configure(pin, "127.0.0.1", port)
    assert srv.url == f"http://127.0.0.1:{port}" and srv._httpd.server_address[0] == "127.0.0.1"
    # bound only to that address: another address on this machine gets nothing
    try:
        socket.create_connection(("127.0.0.2", port), timeout=0.5).close()
        raise AssertionError("must listen only on the given address")
    except OSError:
        pass

    def call(method, path, body=None, cookie="", xi=True):
        c = http.client.HTTPConnection("127.0.0.1", port, timeout=3)
        h = {"Content-Type": "application/json"} if body is not None else {}
        if xi:
            h["X-XI"] = "1"
        if cookie:
            h["Cookie"] = cookie
        c.request(method, path, json.dumps(body) if body is not None else None, h)
        r = c.getresponse()
        data = r.read()
        c.close()
        return r.status, (json.loads(data) if r.getheader("Content-Type", "").startswith("application/json") else data.decode()), r.getheader("Set-Cookie") or ""

    st, page, _ = call("GET", "/")
    assert st == 200 and "<title>Lights (local)</title>" in page
    assert call("GET", "/state")[0] == 401
    assert call("POST", "/tap", {"kind": "back"})[0] == 401
    # a request with a nonsense length is refused straight away
    for bad in ("-1", "abc"):
        c = http.client.HTTPConnection("127.0.0.1", port, timeout=3)
        c.request("POST", "/login", None, {"X-XI": "1", "Content-Type": "application/json", "Content-Length": bad})
        assert c.getresponse().status == 400, bad
        c.close()
    # a form from another site can't post (no X-XI header)
    assert call("POST", "/login", {"pin": "4321"}, xi=False)[0] == 403
    # wrong PINs are refused, then it locks; even the right PIN waits
    for _ in range(MAX_WRONG - 1):
        st, body, _ = call("POST", "/login", {"pin": "0000"})
        assert st == 403 and "isn't right" in body["error"], body
    st, body, _ = call("POST", "/login", {"pin": "0000"})
    assert st == 403 and "locked" in body["error"]
    st, body, _ = call("POST", "/login", {"pin": "4321"})
    assert st == 403 and "Too many" in body["error"]
    clock[0] += LOCK_SECONDS + 1
    st, body, cookie = call("POST", "/login", {"pin": "4321"})
    assert st == 200 and cookie.startswith(COOKIE + "=") and "HttpOnly" in cookie and "SameSite=Strict" in cookie
    session = cookie.split(";")[0]
    st, state, _ = call("GET", "/state", cookie=session)
    assert st == 200 and state["scenes"][0]["id"] == "s1"
    # a scene tap lands in the queue for the Tk thread
    st, _, _ = call("POST", "/tap", {"kind": "scene", "sceneId": "s1", "snap": True}, cookie=session)
    assert st == 200 and srv.taps.get_nowait() == {"kind": "scene", "sceneId": "s1", "snap": True}
    assert call("POST", "/tap", {"kind": "launch"}, cookie=session)[0] == 400
    # sessions run out after 12 hours
    clock[0] += SESSION_SECONDS + 1
    assert call("GET", "/state", cookie=session)[0] == 401
    # the Art-Net address and the 2.x network are never used
    assert not usable_address("2.0.0.10") and not usable_address("192.168.1.50", "192.168.1.50")
    assert usable_address("192.168.1.50", "2.0.0.10") and not usable_address("8.8.8.8")
    # PIN cleared in XI Booking: it stops listening
    srv.configure(None, "127.0.0.1", port)
    assert not srv.url
    try:
        socket.create_connection(("127.0.0.1", port), timeout=0.5).close()
        raise AssertionError("must stop listening when the PIN is cleared")
    except OSError:
        pass
    print("local selftest ok")


if __name__ == "__main__":
    local_selftest()

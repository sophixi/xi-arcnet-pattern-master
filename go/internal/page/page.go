// Package page is the lighting PC's own small page for staff phones on the staff Wi-Fi, for when the internet is down:
// the scenes, quick colours, the master dimmer and blackout. It's off until a PIN is set in XI Booking, and listens only
// on the PC's Wi-Fi address, never on the lighting network. Windows needs a firewall rule for TCP 8787.
package page

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/link"
)

const (
	Port     = 8787
	session  = 12 * time.Hour
	maxWrong = 5
	lockFor  = 3 * time.Minute
	cookie   = "xi_local"
	maxBody  = 4096
	policy   = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'"
)

//go:embed page.html
var html []byte

// Server is the page. Look returns what it shows and Tap does something; both are called from any goroutine.
type Server struct {
	Look func() any
	Tap  func(link.Tap) bool

	now  func() time.Time
	port int

	mu       sync.Mutex
	pin      link.PIN
	address  string
	server   *http.Server // nil = off
	problem  string
	sessions map[string]time.Time
	wrong    int
	locked   time.Time
}

// New is a page that's off.
func New(look func() any, tap func(link.Tap) bool) *Server {
	return &Server{Look: look, Tap: tap, now: time.Now, port: Port, sessions: map[string]time.Time{}}
}

// Configure listens on address while there's a PIN and stops otherwise. The same settings again change nothing, except
// that an address that couldn't be used is tried again.
func (s *Server) Configure(pin *link.PIN, address string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p link.PIN
	if pin != nil && pin.Salt != "" && pin.Hash != "" {
		p = *pin
	}
	if p != s.pin { // a new PIN signs every phone out
		clear(s.sessions)
		s.pin = p
	}
	if p == (link.PIN{}) {
		address = ""
	}
	if address == s.address {
		return
	}
	if s.server != nil {
		s.server.Close()
	}
	s.server, s.address, s.problem = nil, "", ""
	if address == "" {
		return
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(address, strconv.Itoa(s.port)))
	if err != nil {
		s.problem = fmt.Sprintf("The backup page can't start: %v", err)
		return
	}
	s.address = address
	s.server = &http.Server{Addr: ln.Addr().String(), Handler: s, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	go s.server.Serve(ln)
}

// URL is where phones find it, "" = off.
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server == nil {
		return ""
	}
	return "http://" + s.server.Addr
}

// Problem says why it isn't there.
func (s *Server) Problem() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problem
}

func answer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, code int, why string) {
	answer(w, code, map[string]string{"error": why})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", policy)
	in := func() bool {
		c, err := r.Cookie(cookie)
		if err != nil || !s.signedIn(c.Value) {
			answer(w, http.StatusUnauthorized, map[string]bool{"signIn": true})
			return false
		}
		return true
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(html)
	case "GET /state":
		if in() {
			answer(w, http.StatusOK, s.Look())
		}
	case "POST /login", "POST /tap":
		// only the page's own calls: JSON with our header, which a form on another site can't send
		if r.Header.Get("X-XI") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			refuse(w, http.StatusForbidden, "Not allowed")
			return
		}
		var body map[string]any
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body) != nil || body == nil {
			refuse(w, http.StatusBadRequest, "Bad request")
			return
		}
		if r.URL.Path == "/login" {
			pin, _ := body["pin"].(string)
			key, why := s.signIn(pin)
			if why != "" {
				refuse(w, http.StatusForbidden, why)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: cookie, Value: key, MaxAge: int(session.Seconds()), Path: "/", HttpOnly: true,
				SameSite: http.SameSiteStrictMode})
		} else {
			if !in() {
				return
			}
			tap, ok := readTap(body)
			if !ok {
				refuse(w, http.StatusBadRequest, "Tap a scene or a colour")
				return
			}
			if !s.Tap(tap) {
				refuse(w, http.StatusConflict, "That didn't work. The page may be out of date: try again.")
				return
			}
		}
		answer(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		refuse(w, http.StatusNotFound, "Not here")
	}
}

func (s *Server) signIn(pin string) (key, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if now.Before(s.locked) {
		return "", fmt.Sprintf("Too many wrong PINs. Try again in %d minutes.", int(s.locked.Sub(now).Minutes())+1)
	}
	sum := sha256.Sum256([]byte(s.pin.Salt + ":" + pin)) // as XI Booking's localPinHash
	if s.pin.Hash == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(s.pin.Hash)) == 0 {
		if s.wrong++; s.wrong >= maxWrong {
			s.wrong, s.locked = 0, now.Add(lockFor)
			return "", "Too many wrong PINs. The page is locked for a few minutes."
		}
		return "", "That PIN isn't right."
	}
	s.wrong = 0
	for k, until := range s.sessions {
		if !until.After(now) {
			delete(s.sessions, k)
		}
	}
	key = rand.Text()
	s.sessions[key] = now.Add(session)
	return key, ""
}

func (s *Server) signedIn(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[key].After(s.now())
}

// readTap checks a tap: the same shapes XI Booking reads (its src/lib/lighting-quick.ts readLocalWhat).
func readTap(body map[string]any) (t link.Tap, ok bool) {
	short := func(k string) string {
		v, _ := body[k].(string)
		if r := []rune(v); len(r) > 40 {
			return string(r[:40])
		}
		return v
	}
	t.Kind, _ = body["kind"].(string)
	switch t.Kind {
	case "scene":
		t.SceneID, ok = body["sceneId"].(string)
		t.Snap = body["snap"] == true
		return t, ok && len(t.SceneID) <= 40
	case "colour":
		_, ok = body["name"].(string)
		if t.Name, t.Target = short("name"), short("target"); t.Target == "" {
			t.Target = "*"
		}
		return t, ok
	case "master":
		n, ok := body["level"].(float64)
		t.Level = int(math.Round(min(max(n, 0), 100)))
		return t, ok
	case "blackout":
		t.On = body["on"] == true
		return t, true
	}
	return t, t.Kind == "back" || t.Kind == "takeBack"
}

// WiFi is the address this PC reaches the internet from, for the page; the lighting port has no way out. Only a private
// address that isn't on the lighting network, "" = none.
func WiFi(lighting string) string {
	c, err := net.Dial("udp4", "8.8.8.8:53") // nothing is sent: it only picks the network port
	if err != nil {
		return ""
	}
	defer c.Close()
	if ip := c.LocalAddr().(*net.UDPAddr).IP.String(); Usable(ip, lighting) {
		return ip
	}
	return ""
}

// Usable says whether the page may be on this address.
func Usable(ip, lighting string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.Is4() && a.IsPrivate() && ip != lighting
}

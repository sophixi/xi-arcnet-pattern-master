package app

import (
	_ "embed"
	"encoding/json"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/boxes"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/link"
)

// PCAddress is this PC's own page, only for a browser on the PC itself: how it's doing and the code to connect it. The
// program runs in the background, so this takes the place of a window.
const PCAddress = "127.0.0.1:8786"

//go:embed pc.html
var pcHTML []byte

type pcState struct {
	Version    string         `json:"version"`
	FPS        int            `json:"fps"`
	Scene      string         `json:"scene"`
	Problem    string         `json:"problem"`
	Console    string         `json:"console"`
	HandedOver bool           `json:"handedOver"`
	Booking    string         `json:"booking"`
	Code       string         `json:"code"`
	Paired     bool           `json:"paired"`
	Update     string         `json:"update"`
	Boxes      []boxes.Report `json:"boxes"`
}

func (a *App) pcState() (pcState, bool) {
	type half struct {
		state   pcState
		reports func() []boxes.Report
	}
	got := make(chan half, 1)
	if !a.ask(func() {
		l := a.link
		s := pcState{Version: a.Version[:min(len(a.Version), 7)], FPS: int(math.Round(l.FPS)), Problem: a.trouble(), Console: l.Console(),
			HandedOver: a.eng.HandedOver, Booking: l.Summary(), Code: l.PairCode, Paired: l.Status == link.Paired, Update: l.UpdateMessage}
		if sc := a.eng.Scene(a.eng.Cfg.CurrentScene); sc != nil {
			s.Scene = sc.Name
		}
		got <- half{s, l.BoxReports()}
	}) {
		return pcState{}, false
	}
	h := <-got
	h.state.Boxes = h.reports()
	return h.state, true
}

func (a *App) servePC() (io.Closer, error) {
	ln, err := net.Listen("tcp4", PCAddress)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: http.HandlerFunc(a.pc), ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	go srv.Serve(ln)
	return srv, nil
}

func (a *App) pc(w http.ResponseWriter, r *http.Request) {
	// a website that points its own name at this PC would otherwise get in through the browser here
	if host, _, _ := strings.Cut(r.Host, ":"); host != "127.0.0.1" && host != "localhost" {
		http.Error(w, "Not here", http.StatusForbidden)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'")
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(pcHTML)
	case "GET /state":
		h.Set("Content-Type", "application/json")
		if s, ok := a.pcState(); ok {
			json.NewEncoder(w).Encode(s)
		} else {
			io.WriteString(w, `{"error":"busy"}`)
		}
	case "POST /do":
		if r.Header.Get("X-XI") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "Not allowed", http.StatusForbidden)
			return
		}
		var body struct {
			What string `json:"what"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body)
		switch body.What {
		case "pair":
			a.ask(func() {
				if a.link.Status == link.Off {
					a.link.StartPairing()
				}
			})
		case "takeBack":
			a.tap(link.Tap{Kind: "takeBack"})
		}
		io.WriteString(w, "{}")
	default:
		http.Error(w, "Not here", http.StatusNotFound)
	}
}

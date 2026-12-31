package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	webpkg "github.com/sophixi/xi-arcnet-pattern-master/go/internal/web"
)

// Push hears from a hosted service (Pusher Channels) the moment something changes on XI Booking. It only ever carries a
// version number: no scenes, no keys. When it can't connect nothing is lost but speed.
type Push struct {
	sign func(socket, channel string) (string, error)
	on   func(version int)
	url  func(PushInfo) string // tests use their own
	wait []time.Duration

	mu    sync.Mutex
	info  *PushInfo
	stop  context.CancelFunc
	since time.Time // zero = not connected
	why   string    // the last connection ended
}

// PushInfo is where to listen.
type PushInfo struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	Cluster  string `json:"cluster"`
	Channel  string `json:"channel"`
}

const pongWait = 30 * time.Second

var (
	pushKey     = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)
	pushCluster = regexp.MustCompile(`^[A-Za-z0-9-]{1,20}$`)
)

func (i *PushInfo) valid() bool {
	return i != nil && i.Provider == "pusher" && pushKey.MatchString(i.Key) && pushCluster.MatchString(i.Cluster) &&
		strings.HasPrefix(i.Channel, "private-xi-lighting-") && len(i.Channel) <= 164
}

// NewPush: sign gets XI Booking's word that this PC may hear the channel; on is told every new version.
func NewPush(sign func(socket, channel string) (string, error), on func(version int)) *Push {
	return &Push{sign: sign, on: on, wait: []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second},
		url: func(i PushInfo) string {
			return fmt.Sprintf("wss://ws-%s.pusher.com:443/app/%s?protocol=7&client=xi-pattern-master&version=1.0&flash=false", i.Cluster, i.Key)
		}}
}

// Configure starts, keeps or stops the connection. The same settings again change nothing.
func (p *Push) Configure(info *PushInfo) {
	if !info.valid() {
		info = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if info == nil && p.info == nil || info != nil && p.info != nil && *info == *p.info {
		return
	}
	if p.stop != nil {
		p.stop()
		p.stop = nil
	}
	p.info, p.since, p.why = info, time.Time{}, ""
	if info != nil {
		ctx, stop := context.WithCancel(context.Background())
		p.stop = stop
		go p.run(ctx, *info)
	}
}

// Since is when it connected, zero when it isn't.
func (p *Push) Since() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.since
}

// Problem says why changes don't arrive at once, "" when they do, or nobody asked for it.
func (p *Push) Problem() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.info == nil || !p.since.IsZero() {
		return ""
	}
	return p.why
}

// Connected says whether changes arrive at once.
func (p *Push) Connected() bool { return !p.Since().IsZero() }

func (p *Push) set(ctx context.Context, since time.Time, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() == nil { // not one that was stopped meanwhile
		p.since, p.why = since, why
	}
}

func (p *Push) run(ctx context.Context, info PushInfo) {
	for tries := 0; ctx.Err() == nil; {
		connected, err := p.session(ctx, info)
		why := "it ended"
		if err != nil {
			why = err.Error()
		}
		p.set(ctx, time.Time{}, why)
		if connected {
			tries = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(p.wait[min(tries, len(p.wait)-1)]):
		}
		tries++
	}
}

func (p *Push) session(ctx context.Context, info PushInfo) (connected bool, err error) {
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(dial, p.url(info), &websocket.DialOptions{HTTPClient: webpkg.Client(0)})
	if err != nil {
		return false, err
	}
	defer ws.CloseNow()
	send := func(event string, data any) error {
		b, _ := json.Marshal(map[string]any{"event": event, "data": data})
		return ws.Write(ctx, websocket.MessageText, b)
	}
	// Reading has to go on while a quiet connection is tried out with a ping.
	got := make(chan []byte)
	broken := make(chan error, 1)
	reading, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for {
			_, b, err := ws.Read(reading)
			if err != nil {
				broken <- err
				return
			}
			select {
			case got <- b:
			case <-reading.Done():
				return
			}
		}
	}()
	quiet := 2 * time.Minute
	pinged := false
	for {
		wait := quiet
		if pinged {
			wait = pongWait
		}
		var b []byte
		select {
		case b = <-got:
			pinged = false
		case err := <-broken:
			return connected, err
		case <-time.After(wait):
			if pinged {
				return connected, errors.New("no reply to a ping")
			}
			pinged = true
			if err := send("pusher:ping", struct{}{}); err != nil {
				return connected, err
			}
			continue
		}
		var msg struct {
			Event   string          `json:"event"`
			Channel string          `json:"channel"`
			Data    json.RawMessage `json:"data"`
		}
		if json.Unmarshal(b, &msg) != nil {
			continue
		}
		var inner string // data comes as text with JSON in it
		if json.Unmarshal(msg.Data, &inner) == nil {
			msg.Data = json.RawMessage(inner)
		}
		var data struct {
			Socket  string  `json:"socket_id"`
			Quiet   float64 `json:"activity_timeout"`
			Message string  `json:"message"`
			V       int     `json:"v"`
		}
		json.Unmarshal(msg.Data, &data)
		switch msg.Event {
		case "pusher:connection_established":
			if data.Quiet > 0 {
				quiet = time.Duration(data.Quiet * float64(time.Second))
			}
			auth, err := p.sign(data.Socket, info.Channel)
			if err == nil {
				err = send("pusher:subscribe", map[string]string{"channel": info.Channel, "auth": auth})
			}
			if err != nil {
				return connected, err
			}
		case "pusher_internal:subscription_succeeded":
			connected = true
			p.set(ctx, time.Now(), "")
		case "pusher:ping":
			if err := send("pusher:pong", struct{}{}); err != nil {
				return connected, err
			}
		case "pusher:error":
			return connected, errors.New(data.Message)
		case "change":
			if msg.Channel == info.Channel && data.V > 0 && ctx.Err() == nil {
				p.on(data.V)
			}
		}
	}
}

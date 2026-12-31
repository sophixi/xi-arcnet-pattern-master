package link

import (
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/beat"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/config"
)

// State is what XI Booking says should be playing (its src/server/lighting.ts DevicePayload). Looks are kept as they
// came: config.ParseLook makes them safe. The last one is saved with the settings, so a restart without internet comes
// back the same.
type State struct {
	Changed     bool    `json:"changed"`
	PollSeconds float64 `json:"pollSeconds"`

	Version    string             `json:"version"`
	Claim      int                `json:"claim"` // goes up with every Take back control
	SceneID    string             `json:"sceneId"`
	Scenes     []SceneIn          `json:"scenes"`
	SceneFade  *float64           `json:"sceneFade,omitempty"` // instead of the scene's own (Snap)
	Overrides  map[string]any     `json:"overrides"`           // zone id -> look, on top of the scene
	Master     *float64           `json:"master"`
	AreaLevels map[string]float64 `json:"areaLevels"`
	Blackout   bool               `json:"blackout"`
	Beat       map[string]any     `json:"beat,omitempty"`
	Cues       []Cue              `json:"cues"`
	HoldUntil  *string            `json:"holdUntil"`
	ShowUntil  string             `json:"showUntil,omitempty"` // a show is on until then: don't restart for an update
	Autopilot  *AutopilotIn       `json:"autopilot"`
	Playlist   *PlaylistIn        `json:"playlist"` // instead of Autopilot
	HandedOver bool               `json:"handedOver"`
	Tempo      *TempoIn           `json:"tempo"`           // tapped on a phone, for lights that aren't following a CDJ
	Songs      *SongsIn           `json:"songs,omitempty"` // left out by an older XI Booking
	Venue      map[string]any     `json:"venue,omitempty"`
	Groups     *[]Group           `json:"groups,omitempty"` // left out by an older XI Booking: nothing changes
	Setup      *Setup             `json:"setup,omitempty"`
	Media      []MediaFile        `json:"media"`
	Push       *PushInfo          `json:"push,omitempty"`
	Local      *PIN               `json:"local,omitempty"`
	Quick      []QuickColour      `json:"quickColours"`
	QuickOn    string             `json:"quickTarget"`
	GridPins   []string           `json:"gridPins"`

	// Asked for once, each with its own id.
	UpdateCheck *Request `json:"updateCheck"`
	FindBoxes   *Request `json:"findBoxes"`
	ConsoleGone *Request `json:"consoleGone,omitempty"`

	// Over by themselves after some seconds. Never from a saved state.
	Test   *TestIn  `json:"test,omitempty"`
	Aiming *AimIn   `json:"aiming,omitempty"`
	Flash  *FlashIn `json:"flash,omitempty"`
	Watch  *WatchIn `json:"watch,omitempty"`
	Lamps  []LampIn `json:"lamps,omitempty"`

	scenes []config.Scene // Scenes, checked
	beatAt float64        // when Tempo's beat fell, on the tracker's clock. A saved state doesn't know: any place will do
}

type (
	SceneIn struct {
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Fade  *float64       `json:"fadeSeconds"`
		Looks map[string]any `json:"looks"`
		Beat  map[string]any `json:"beat"`
	}
	Cue struct {
		ID      string `json:"id"`
		At      string `json:"at"`
		SceneID string `json:"sceneId"` // a playlist's first scene
		Label   string `json:"label"`
		// Left out for a cue that plays one scene. Its run is the one XI Booking records for this cue, so the state that
		// comes back after the report carries on instead of starting it over.
		Playlist *PlaylistIn `json:"playlist"`
	}
	AutopilotIn struct {
		BPM    float64  `json:"bpm"`
		Loops  int      `json:"loops"`
		Scenes []string `json:"scenes"`
	}
	// PlaylistIn is scenes one after another, each for its own time (XI Booking's src/lib/lighting-playlists.ts).
	PlaylistIn struct {
		ID     string    `json:"id"`
		Run    string    `json:"run"`  // a new one for every Play or skip
		From   string    `json:"from"` // the block it starts at
		Repeat bool      `json:"repeat"`
		Items  []BlockIn `json:"items"`
	}
	BlockIn struct {
		ID      string  `json:"id"`
		Scene   string  `json:"scene"`
		Seconds float64 `json:"seconds"`
		Beats   float64 `json:"beats"`
	}
	TempoIn struct {
		BPM         float64 `json:"bpm"`
		ID          string  `json:"id"` // a new one for every new tap
		SinceBeatMS float64 `json:"sinceBeatMs"`
	}
	// Group is lights added on XI Booking's Lights page: one zone here.
	Group struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Area     string `json:"area"`
		IP       string `json:"ip"`
		Port     int    `json:"port"`
		Start    int    `json:"start"`
		Count    int    `json:"count"`
		Reverse  bool   `json:"reverse"`
		Channels any    `json:"channels"`
		Spots    any    `json:"spots"`
		Dead     any    `json:"dead"` // no dead zones in the room: null
		Map      any    `json:"map"`
		ByHand   bool   `json:"byHand,omitempty"`  // only a person makes these come on
		Pressed  string `json:"pressed,omitempty"` // for a minute after one did: which time that was
	}
	// Setup is what was changed on Boxes & zones, and saved boxes to look after.
	Setup struct {
		Edits []Edit   `json:"edits"`
		Boxes []string `json:"boxes"`
	}
	Edit struct {
		ID     string         `json:"id"`
		Kind   string         `json:"kind"` // zone, remove, order or settings
		Zone   string         `json:"zone,omitempty"`
		New    bool           `json:"new,omitempty"`
		After  string         `json:"after,omitempty"`
		Fields map[string]any `json:"fields,omitempty"`
		Zones  []string       `json:"zones,omitempty"`
	}
	MediaFile struct {
		File   string  `json:"file"`
		SHA256 string  `json:"sha256"`
		Size   float64 `json:"size"`
	}
	PIN struct {
		Salt string `json:"salt"`
		Hash string `json:"pinHash"`
	}
	QuickColour struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	Request struct {
		ID string `json:"id"`
	}
	TestIn struct {
		Zone        string  `json:"zone"`
		ID          string  `json:"id"`
		SecondsLeft float64 `json:"secondsLeft"`
		Light       *int    `json:"light"`
		Channel     *int    `json:"channel"`
	}
	AimIn struct {
		Zone        string  `json:"zone"`
		Light       int     `json:"light"`
		Pan         float64 `json:"pan"`
		Tilt        float64 `json:"tilt"`
		Solo        bool    `json:"solo"` // only the light being aimed is lit
		Mark        bool    `json:"mark"` // marking a dead zone
		SecondsLeft float64 `json:"secondsLeft"`
	}
	FlashIn struct {
		Zones       map[string][]int `json:"zones"` // null = the whole zone
		SecondsLeft float64          `json:"secondsLeft"`
		Strobe      float64          `json:"strobe"`
	}
	// LampIn is Lamp on or Lamp off for one zone, sent for a minute and done once.
	LampIn struct {
		Zone string `json:"zone"`
		ID   string `json:"id"`
		On   bool   `json:"on"`
	}
	WatchIn struct {
		IP          string  `json:"ip"`
		Port        int     `json:"port"`
		SecondsLeft float64 `json:"secondsLeft"`
	}
)

// UnmarshalJSON reads what it can: something in a shape this version doesn't know is left out, never the whole state.
func (s *State) UnmarshalJSON(b []byte) error {
	type plain State
	var odd *json.UnmarshalTypeError
	if err := json.Unmarshal(b, (*plain)(s)); err != nil && !errors.As(err, &odd) {
		return err
	}
	s.scenes = make([]config.Scene, 0, len(s.Scenes))
	for _, in := range s.Scenes {
		sc := map[string]any{"id": in.ID, "name": in.Name, "looks": in.Looks}
		if in.Fade != nil {
			sc["fade"] = *in.Fade
		}
		if in.Beat != nil {
			sc["beat"] = in.Beat
		}
		s.scenes = append(s.scenes, config.ParseScene(sc))
	}
	return nil
}

// savedState reads the state kept with the settings, nil when there is none.
func savedState(v any) *State {
	if m, ok := v.(map[string]any); !ok || len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	s := new(State)
	if s.UnmarshalJSON(b) != nil {
		return nil
	}
	return s
}

// number is the count of changes in a version like "12.345".
func (s *State) number() int {
	n := 0
	for _, c := range s.Version {
		if c < '0' || c > '9' || n > math.MaxInt32 {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func (s *State) beat() *beat.Settings {
	if s.Beat == nil {
		return nil
	}
	return new(beat.Parse(s.Beat))
}

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

func clamp(x, lo, hi float64) float64 { return max(lo, min(hi, x)) }

func cut(s string, n int) string {
	r := []rune(s)
	return string(r[:min(len(r), n)])
}

func (r *Request) id() string {
	if r == nil {
		return ""
	}
	return r.ID
}

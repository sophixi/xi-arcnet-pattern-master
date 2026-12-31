package changes

import (
	"bytes"
	"log"
	"os"
	"testing"
	"time"
)

func TestSay(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	log.SetFlags(0)
	at := time.Unix(1e9, 0)
	now = func() time.Time { return at }
	defer func() { log.SetOutput(os.Stderr); log.SetFlags(log.LstdFlags); now = time.Now }()
	var l Log
	for i, c := range []struct {
		text string
		wait time.Duration
		want string
	}{
		{"", 0, ""}, // nothing's wrong, and nothing was
		{"gone", 0, "box: gone\n"},
		{"gone", time.Hour, ""},
		{"", 0, "box: fine again\n"},
		{"gone", time.Second, ""}, // on and off: later, if it's still so
		{"gone", time.Minute, "box: gone\n"},
	} {
		at = at.Add(c.wait)
		out.Reset()
		l.Say("box", c.text)
		if out.String() != c.want {
			t.Errorf("%d: %q, not %q", i, out.String(), c.want)
		}
	}
}

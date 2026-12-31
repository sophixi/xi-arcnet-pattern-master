// Package changes writes to the log when something becomes different, and not over and over while it stays that way.
package changes

import (
	"log"
	"sync"
	"time"
)

const gap = 30 * time.Second // between two lines about one thing, for something that keeps going on and off

// Log remembers what was last said about each thing. The zero value is ready to use.
type Log struct {
	mu   sync.Mutex
	said map[string]line
}

type line struct {
	text string
	at   time.Time
}

var now = time.Now

// Say logs "about: text" when that isn't what was said last. "" = nothing's wrong, which is only worth a line after
// something was. Call it as often as you like with how things are.
func (l *Log) Say(about, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	was, before := l.said[about]
	if was.text == text || before && now().Sub(was.at) < gap {
		return
	}
	if l.said == nil {
		l.said = map[string]line{}
	}
	l.said[about] = line{text, now()}
	if text == "" {
		text = "fine again"
	}
	log.Printf("%s: %s", about, text)
}

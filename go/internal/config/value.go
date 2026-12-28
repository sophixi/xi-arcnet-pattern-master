// Package config reads and checks the settings file, the zones and the looks. The file is the Python app's
// xi_config.json: both apps can use the same one.
package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// fields is something read from JSON whose shape isn't trusted yet.
type fields map[string]any

func asFields(v any) fields {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func (f fields) has(key string) bool { _, ok := f[key]; return ok }

// number reads a number, also one written as text or as true/false. ok is false for anything else.
func number(v any) (n float64, ok bool) {
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case bool:
		if x {
			n = 1
		}
	case string:
		var err error
		if n, err = strconv.ParseFloat(strings.TrimSpace(x), 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, !math.IsNaN(n)
}

// text reads a string; numbers become text, nothing becomes "".
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func clamp(x, lo, hi float64) float64 { return max(lo, min(hi, x)) }

// whole rounds to the nearest whole number between lo and hi.
func whole(x, lo, hi float64) int { return int(math.RoundToEven(clamp(x, lo, hi))) }

// wholeUp is the same with halves going up, as XI Booking rounds; def when v isn't a number.
func wholeUp(v any, def, lo, hi int) int {
	n, ok := number(v)
	if !ok || math.IsInf(n, 0) {
		return def
	}
	return int(clamp(math.Floor(n+0.5), float64(lo), float64(hi)))
}

func oneOf(v any, def string, all ...string) string {
	s, _ := v.(string)
	for _, a := range all {
		if s == a {
			return s
		}
	}
	return def
}

// cut keeps the first n characters.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// need reads the settings that must be right for a file to be used at all, and remembers the first that isn't.
type need struct {
	in  fields
	err error
}

func (n *need) number(key string, def, lo, hi float64) float64 {
	if !n.in.has(key) {
		return def
	}
	x, ok := number(n.in[key])
	if !ok {
		if n.err == nil {
			n.err = fmt.Errorf("%s isn't a number", key)
		}
		return def
	}
	return clamp(x, lo, hi)
}

func (n *need) whole(key string, def, lo, hi int) int {
	return int(n.number(key, float64(def), float64(lo), float64(hi)))
}

func (n *need) flag(key string, def bool) bool {
	if !n.in.has(key) {
		return def
	}
	return truthy(n.in[key])
}

func (n *need) text(key, def string) string {
	if !n.in.has(key) {
		return def
	}
	return text(n.in[key])
}

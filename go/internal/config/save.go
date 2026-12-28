package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
)

// Open reads the settings when the program starts. A good file is copied beside itself (.backup), and that copy is used
// when the file is damaged (the PC lost power while saving): starting from nothing would lose the zones and the XI
// Booking key. The damaged one is kept as .damaged. note says what went wrong, "" when nothing did.
func Open(path string) (c *Config, note string) {
	c, err := read(path)
	switch {
	case err == nil:
		if err := copyFile(path, path+".backup"); err != nil {
			note = fmt.Sprintf("couldn't back up the settings: %v", err)
		}
		return c, note
	case errors.Is(err, os.ErrNotExist):
		if _, err := os.Stat(path + ".backup"); err != nil {
			c, _ = Parse(map[string]any{"config_version": 2})
			return c, "no settings yet: starting with the main array"
		}
	default:
		copyFile(path, path+".damaged")
	}
	if b, berr := read(path + ".backup"); berr == nil {
		return b, fmt.Sprintf("the settings couldn't be read (%v): using the last good copy", err)
	}
	c, _ = Parse(map[string]any{"config_version": 2})
	return c, fmt.Sprintf("the settings couldn't be read (%v) and there's no good copy: starting with the main array", err)
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err == nil {
		err = writeFile(to, b)
	}
	return err
}

// writeFile writes beside the file and swaps, so it's always whole.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // the XI Booking key is in it
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Snapshot is a copy that stays as it is while the lights carry on, to save from another goroutine. Looks and scenes are
// only ever replaced whole, so they can be shared.
func (c *Config) Snapshot() *Config {
	s := *c
	s.Zones, s.Scenes, s.SetupDone = slices.Clone(c.Zones), slices.Clone(c.Scenes), slices.Clone(c.SetupDone)
	s.AreaLevels = maps.Clone(c.AreaLevels)
	return &s
}

// Save writes the settings file.
func (c *Config) Save(path string) error {
	b, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

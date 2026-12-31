// Package keeper keeps the lights running. It starts the program that drives them, starts it again when it stops or
// hangs, and goes back to the version before when a new one doesn't hold up. It changes as little as possible itself:
// updates replace the program it starts, never the keeper that is running.
//
// In the folder:
//
//	xi-lighting.exe               the keeper, and the program too until the first update
//	versions/<version>/...exe     what updates brought
//	versions.json                 which one runs
package keeper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"time"
)

const (
	// ExitRestart is how the program asks to be started again at once, for a new version.
	ExitRestart = 42
	// Beat is the line the program prints every second while the lights are being worked out.
	Beat = "ok"

	// Stopped is the environment variable that tells the program why the one before it stopped by itself.
	Stopped = "XI_LIGHTING_STOPPED"

	maxTrialFailures = 2
	keptBad          = 20
)

// Timing is how patient the keeper is.
type Timing struct {
	FirstBeat time.Duration // to start up
	Beats     time.Duration // between beats
	Trial     time.Duration // how long a new version has to run without stopping
	Pause     time.Duration // before starting again, doubled each time up to MaxPause
	MaxPause  time.Duration
	Stop      time.Duration // to finish when asked to
}

// Usual is for the lighting PC.
var Usual = Timing{FirstBeat: time.Minute, Beats: 15 * time.Second, Trial: 10 * time.Minute, Pause: time.Second, MaxPause: 30 * time.Second, Stop: 10 * time.Second}

// Versions is versions.json. "" = the program next to it.
type Versions struct {
	Current  string   `json:"current"`
	Previous string   `json:"previous"`
	Trial    bool     `json:"trial"`    // current hasn't proved itself yet
	Failures int      `json:"failures"` // how often it stopped during the trial
	Bad      []string `json:"bad"`      // versions that didn't hold up: not installed again
	Note     string   `json:"note"`     // the last thing that went wrong, for the status report
}

func versionsFile(root string) string { return filepath.Join(root, "versions.json") }

// Read is what versions.json says; without one the program next to it runs.
func Read(root string) (v Versions) {
	b, err := os.ReadFile(versionsFile(root))
	if err != nil || json.Unmarshal(b, &v) != nil {
		return Versions{}
	}
	return v
}

func (v *Versions) write(root string) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := versionsFile(root) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, versionsFile(root))
}

// Name is the program's file name.
func Name() string {
	if runtime.GOOS == "windows" {
		return "xi-lighting.exe"
	}
	return "xi-lighting"
}

var plain = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,60}$`)

// Program is where a version lives.
func Program(root, version string) string {
	if !plain.MatchString(version) {
		return filepath.Join(root, Name())
	}
	return filepath.Join(root, "versions", version, Name())
}

// Install makes a tested program the one that runs from the next start on, on trial.
func Install(root, version, program string) error {
	if !plain.MatchString(version) {
		return fmt.Errorf("strange version name %q", version)
	}
	v := Read(root)
	to := Program(root, version)
	if v.Current == version {
		return errors.New("that version is already running")
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := copyFile(program, to); err != nil {
		return err
	}
	old := v.Previous
	if !v.Trial { // one that is still on trial isn't good enough to come back to
		v.Previous = v.Current
	}
	v.Current, v.Trial, v.Failures = version, true, 0
	if err := v.write(root); err != nil {
		return err
	}
	for _, gone := range []string{old} {
		if gone != "" && gone != v.Current && gone != v.Previous {
			os.RemoveAll(filepath.Dir(Program(root, gone)))
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}

// failed notes that the current version stopped by itself, and goes back when it was on trial once too often.
func (v *Versions) failed(root, why string) {
	if !v.Trial {
		return
	}
	v.Failures++
	if v.Failures >= maxTrialFailures {
		v.back(why)
	}
	if err := v.write(root); err != nil {
		log.Print("keeper: ", err)
	}
}

func (v *Versions) back(why string) {
	log.Printf("keeper: version %s doesn't hold up (%s): going back to %q", v.Current, why, v.Previous)
	v.Note = fmt.Sprintf("Version %s didn't hold up (%s), so the one before it is running.", short(v.Current), why)
	v.Bad = append(v.Bad, v.Current)
	v.Bad = v.Bad[max(0, len(v.Bad)-keptBad):]
	v.Current, v.Previous, v.Trial, v.Failures = v.Previous, "", false, 0
}

func short(v string) string { return v[:min(len(v), 7)] }

// IsBad says whether a version was tried before and didn't hold up.
func IsBad(root, version string) bool { return slices.Contains(Read(root).Bad, version) }

// Run keeps the program running until stop closes. args are what it's started with; its output goes to out.
func Run(root string, args []string, out io.Writer, t Timing, stop <-chan struct{}) {
	pause := t.Pause
	stopped := ""
	for {
		v := Read(root)
		program := Program(root, v.Current)
		if _, err := os.Stat(program); err != nil && v.Current != "" {
			v.back("its file is gone")
			if err := v.write(root); err != nil {
				log.Print("keeper: ", err)
			}
			continue
		}
		started := time.Now()
		why := runOnce(program, args, stopped, out, t, stop, func() { // it has run long enough
			if v := Read(root); v.Trial {
				v.Trial, v.Failures, v.Note = false, 0, ""
				if err := v.write(root); err != nil {
					log.Print("keeper: ", err)
				}
				log.Printf("keeper: version %s holds up", v.Current)
			}
		})
		select {
		case <-stop:
			return
		default:
		}
		stopped = why
		if why == "" {
			pause = t.Pause
			continue
		}
		log.Printf("keeper: the program stopped after %s: %s", time.Since(started).Round(time.Second), why)
		v = Read(root)
		v.failed(root, why)
		if time.Since(started) > t.Trial {
			pause = t.Pause
		}
		select {
		case <-stop:
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, t.MaxPause)
	}
}

// runOnce runs the program till it ends: "" = it asked to be started again, or stop closed.
func runOnce(program string, args []string, stopped string, out io.Writer, t Timing, stop <-chan struct{}, proved func()) string {
	cmd := exec.Command(program, args...)
	cmd.Stderr = out
	cmd.Env = append(os.Environ(), Stopped+"="+stopped)
	hide(cmd)
	in, err := cmd.StdinPipe() // closing it asks the program to finish
	if err != nil {
		return err.Error()
	}
	beats, err := cmd.StdoutPipe()
	if err != nil {
		return err.Error()
	}
	if err := cmd.Start(); err != nil {
		return err.Error()
	}
	beat := make(chan struct{}, 1)
	ended := make(chan error, 1)
	go func() {
		lines := bufio.NewScanner(beats)
		for lines.Scan() {
			if lines.Text() == Beat {
				select {
				case beat <- struct{}{}:
				default:
				}
			}
		}
		io.Copy(io.Discard, beats)
		ended <- cmd.Wait()
	}()
	quiet := time.NewTimer(t.FirstBeat)
	defer quiet.Stop()
	trial := time.NewTimer(t.Trial)
	defer trial.Stop()
	for {
		select {
		case <-beat:
			quiet.Reset(t.Beats)
		case <-trial.C:
			proved()
		case <-quiet.C:
			cmd.Process.Kill()
			<-ended
			return "it hung"
		case <-stop:
			in.Close()
			select {
			case <-ended:
			case <-time.After(t.Stop):
				cmd.Process.Kill()
				<-ended
			}
			return ""
		case err := <-ended:
			in.Close()
			if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == ExitRestart {
				return ""
			}
			if err == nil {
				return "it finished by itself"
			}
			return err.Error()
		}
	}
}

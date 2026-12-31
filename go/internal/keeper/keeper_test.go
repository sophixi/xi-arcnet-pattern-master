package keeper

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test program plays the lighting program too: what it does is in the file "does" next to it.
func TestMain(m *testing.M) {
	exe, _ := os.Executable()
	what, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "does"))
	if err != nil {
		os.Exit(m.Run())
	}
	root := os.Args[1]
	f, _ := os.OpenFile(filepath.Join(root, "runs"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintf(f, "%s ", what)
	f.Close()
	os.WriteFile(filepath.Join(root, "stopped"), []byte(os.Getenv(Stopped)), 0o644)
	go func() {
		io.Copy(io.Discard, os.Stdin)
		os.WriteFile(filepath.Join(root, "asked"), nil, 0o644)
		os.Exit(0)
	}()
	switch strings.Fields(string(what))[0] {
	case "crash":
		os.Exit(3)
	case "hang":
		fmt.Println(Beat)
		time.Sleep(time.Hour)
	case "restart":
		os.Remove(filepath.Join(filepath.Dir(exe), "does"))
		os.WriteFile(filepath.Join(filepath.Dir(exe), "does"), []byte("good"), 0o644)
		os.Exit(ExitRestart)
	default:
		for {
			fmt.Println(Beat)
			time.Sleep(20 * time.Millisecond)
		}
	}
}

var quick = Timing{FirstBeat: 3 * time.Second, Beats: 400 * time.Millisecond, Trial: 900 * time.Millisecond, Pause: 10 * time.Millisecond,
	MaxPause: 50 * time.Millisecond, Stop: 3 * time.Second}

func setUp(t *testing.T, does string) string {
	root := t.TempDir()
	exe, _ := os.Executable()
	if err := copyFile(exe, Program(root, "")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "does"), []byte(does), 0o644)
	return root
}

func add(t *testing.T, root, version, does string) {
	exe, _ := os.Executable()
	if err := Install(root, version, exe); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(filepath.Dir(Program(root, version)), "does"), []byte(does), 0o644)
}

func runs(root string) string {
	b, _ := os.ReadFile(filepath.Join(root, "runs"))
	return strings.TrimSpace(string(b))
}

func run(root string, d time.Duration) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		Run(root, []string{root}, io.Discard, quick, stop)
		close(done)
	}()
	time.Sleep(d)
	close(stop)
	<-done
}

func TestStartsAgain(t *testing.T) {
	t.Parallel()
	root := setUp(t, "crash")
	run(root, time.Second)
	if n := len(strings.Fields(runs(root))); n < 5 {
		t.Fatal("started only", n, "times")
	}
	if why, _ := os.ReadFile(filepath.Join(root, "stopped")); string(why) != "exit status 3" {
		t.Fatalf("told it stopped because %q", why)
	}
	root = setUp(t, "hang")
	run(root, 1500*time.Millisecond)
	if n := len(strings.Fields(runs(root))); n < 2 {
		t.Fatal("a program that hangs must be started again:", runs(root))
	}
}

func TestStopsWhenAsked(t *testing.T) {
	t.Parallel()
	root := setUp(t, "good")
	run(root, 300*time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "asked")); err != nil {
		t.Fatal("it should be asked, so it can switch the lights off")
	}
	if runs(root) != "good" {
		t.Fatal(runs(root))
	}
}

func TestNewVersion(t *testing.T) {
	t.Parallel()
	root := setUp(t, "good")
	add(t, root, "v2", "restart")
	run(root, 2*time.Second)
	if v := Read(root); v.Current != "v2" || v.Trial || len(v.Bad) != 0 || runs(root) != "restart good" {
		t.Fatalf("%+v %s", v, runs(root))
	}
	add(t, root, "v3", "crash")
	run(root, time.Second)
	v := Read(root)
	if v.Current != "v2" || v.Trial || !IsBad(root, "v3") || v.Note == "" || runs(root) != "restart good crash crash good" {
		t.Fatalf("%+v %s", v, runs(root))
	}
	add(t, root, "v4", "good")
	add(t, root, "v5", "hang") // v4 never got its trial, so v2 stays the one to come back to
	if v := Read(root); v.Previous != "v2" {
		t.Fatalf("%+v", v)
	}
	run(root, 2*time.Second)
	if v := Read(root); v.Current != "v2" || !IsBad(root, "v5") {
		t.Fatalf("%+v %s", v, runs(root))
	}
}

func TestMissingVersion(t *testing.T) {
	t.Parallel()
	root := setUp(t, "good")
	add(t, root, "v2", "good")
	os.Remove(Program(root, "v2"))
	run(root, 300*time.Millisecond)
	if v := Read(root); v.Current != "" || runs(root) != "good" {
		t.Fatalf("%+v %s", v, runs(root))
	}
	if Install(root, "../x", Program(root, "")) == nil {
		t.Fatal("a version name may not lead out of the folder")
	}
}

// A log that couldn't be opened again goes on as soon as it can.
func TestLogComesBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "lighting.log")
	os.Mkdir(filepath.Dir(path), 0o755)
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.size = maxLog
	os.Rename(filepath.Dir(path), filepath.Dir(path)+".away")
	if _, err := l.Write([]byte("lost")); err == nil {
		t.Fatal("written nowhere")
	}
	os.Mkdir(filepath.Dir(path), 0o755)
	if _, err := l.Write([]byte("back")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "back" {
		t.Fatalf("%q", b)
	}
}

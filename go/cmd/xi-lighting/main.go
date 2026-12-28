// xi-lighting is the Go version of XI Pattern Master. It runs in the background on the lighting PC and is worked from
// XI Booking.
//
//	xi-lighting install     set it up on this PC (also what a double-click does on Windows)
//	xi-lighting uninstall   take it off again; the settings stay
//	xi-lighting service     what Windows starts: package keeper, which keeps `run` going
//	xi-lighting keep        the same in a terminal
//	xi-lighting run         the lights themselves
//	xi-lighting selftest    check this program without touching anything
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/app"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/keeper"
)

// version is the commit it was built from, set by the build.
var version = "dev"

func main() {
	what, rest := "", []string(nil)
	if len(os.Args) > 1 {
		what, rest = os.Args[1], os.Args[2:]
	}
	flags := flag.NewFlagSet(what, flag.ExitOnError)
	root := flags.String("root", defaultRoot(), "the folder with the settings")
	quiet := flags.Bool("quiet", false, "work everything out but send nothing to the light boxes")
	old := flags.String("old", "", "install: the Python app's folder, for its settings and media")
	flags.Parse(rest)

	var err error
	switch what {
	case "run":
		err = run(*root, !*quiet)
	case "keep":
		err = keep(*root, *quiet, stopSignal())
	case "service":
		err = service(*root)
	case "selftest":
		err = app.SelfTest()
	case "version":
		fmt.Println(version)
	case "", "install":
		err = install(*root, *old)
	case "uninstall":
		err = uninstall(*root)
	default:
		err = fmt.Errorf("%q isn't something this program does", what)
	}
	if errors.Is(err, app.ErrRestart) {
		os.Exit(keeper.ExitRestart)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func stopSignal() <-chan struct{} {
	stop := make(chan struct{})
	got := make(chan os.Signal, 1)
	signal.Notify(got, os.Interrupt, syscall.SIGTERM)
	go func() { <-got; close(stop) }()
	return stop
}

// run plays until its input closes (the keeper is stopping, or gone) or it's interrupted.
func run(root string, send bool) error {
	stop := make(chan struct{})
	go func() {
		over := make(chan struct{})
		go func() { io.Copy(io.Discard, os.Stdin); close(over) }()
		select {
		case <-over:
		case <-stopSignal():
		}
		close(stop)
	}()
	return app.New(app.Options{Root: root, Version: version, Send: send, Beat: os.Stdout, Pages: true}).Run(stop)
}

// keep runs the keeper, with everything said going to lighting.log.
func keep(root string, quiet bool, stop <-chan struct{}) error {
	out, err := keeper.OpenLog(filepath.Join(root, "lighting.log"))
	if err != nil {
		return err
	}
	defer out.Close()
	log.SetOutput(out)
	args := []string{"run", "-root", root}
	if quiet {
		args = append(args, "-quiet")
	}
	keeper.Run(root, args, out, keeper.Usual, stop)
	return nil
}

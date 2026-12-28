package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain lets testdata/windows.ps1 run the half of the installer that a person at the PC runs. GitHub's machines are
// always administrators, so a normal start goes straight to the other half. Built with `go test -c`, this file is the
// whole program, and with XI_AS_PERSON set it begins as that person.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "install", "service", "run", "selftest":
			main()
			return
		}
	}
	if os.Getenv("XI_AS_PERSON") != "" {
		if err := installAsPerson(defaultRoot(), ""); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

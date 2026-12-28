//go:build !windows

package main

import "errors"

var errWindows = errors.New("only for the lighting PC (Windows). Here, use `xi-lighting keep -root <folder>`")

func defaultRoot() string            { return "." }
func service(string) error           { return errWindows }
func install(root, old string) error { return errWindows }
func uninstall(string) error         { return errWindows }

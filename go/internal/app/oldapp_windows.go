package app

import (
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// oldApps are the names the Python app has had.
var oldApps = []string{"xi pattern master.exe", "xipatternmaster.exe"}

func oldAppRunning() bool {
	all, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(all)
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(all, &p); err == nil; err = windows.Process32Next(all, &p) {
		if slices.Contains(oldApps, strings.ToLower(windows.UTF16ToString(p.ExeFile[:]))) {
			return true
		}
	}
	return false
}

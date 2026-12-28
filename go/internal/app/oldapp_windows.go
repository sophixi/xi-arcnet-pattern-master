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
	_, running := OldApp()
	return running
}

// OldApp says if the Python app is open on this PC, and from which file ("" when Windows won't say).
func OldApp() (path string, running bool) {
	all, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(all)
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(all, &p); err == nil; err = windows.Process32Next(all, &p) {
		if slices.Contains(oldApps, strings.ToLower(windows.UTF16ToString(p.ExeFile[:]))) {
			return processFile(p.ProcessID), true
		}
	}
	return "", false
}

func processFile(id uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, id)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/app"
	"github.com/sophixi/xi-arcnet-pattern-master/go/internal/keeper"
)

const (
	runKey     = `Software\Microsoft\Windows\CurrentVersion\Run` // where the Python app has itself started
	oldAppName = "XI Pattern Master"
	account    = `NT AUTHORITY\LocalService` // it needs no more rights than this
	settings   = "xi_config.json"
	pageURL    = "http://" + app.PCAddress
)

func defaultRoot() string { return filepath.Join(os.Getenv("ProgramData"), "XI Lighting") }

// install sets everything up. It runs twice: as the person at the PC, who has the old app, and as an administrator, who
// may add the service.
func install(root, old string) error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return installAsAdmin(root, old)
	}
	fmt.Println("Setting up XI Lighting on this PC.")
	err := installAsPerson(root, old)
	if err != nil {
		fmt.Println("\nThat didn't work:", err)
	} else {
		fmt.Println("\nDone. XI Lighting runs in the background from now on, also after a restart.")
	}
	fmt.Print("Press Enter to close this window.")
	bufio.NewReader(os.Stdin).ReadString('\n')
	return err
}

func installAsPerson(root, old string) error {
	started := startedAtLogin()
	file, open := app.OldApp()
	if old == "" {
		old = oldFolder(started, file)
	}
	if old == "" && open {
		return errors.New("the old Pattern Master is open, but its settings weren't found. Put this file in its folder and open it from there. Nothing was changed")
	}
	if old == "" {
		fmt.Println("The old Pattern Master wasn't found, so this starts without its settings. You'll connect it to XI Venue Management after.")
	} else {
		fmt.Println("Taking over the settings from", old)
	}
	wasOpen := closeOldApp()
	reopen := func() {
		if wasOpen && old != "" {
			exec.Command(filepath.Join(old, oldAppName+".exe")).Start()
		}
	}
	args := []string{"install", "-root", root}
	if old != "" {
		args = append(args, "-old", old)
	}
	fmt.Println("Windows asks for permission now: answer Yes.")
	if err := asAdmin(args); err != nil {
		reopen()
		return err
	}
	if err := waitForPage(); err != nil {
		if !wasOpen {
			return err
		}
		reopen() // it takes the lights from the new one
		return fmt.Errorf("%w. The old Pattern Master has the lights again", err)
	}
	if started != "" { // from now on only the new one starts with the PC. Opening the old app puts this back
		if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
			k.DeleteValue(oldAppName)
			k.Close()
		}
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", pageURL).Start()
}

func startedAtLogin() string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(oldAppName)
	return v
}

// oldFolder is where the Python app keeps its settings: the folder it's open from now, the one it starts from with the
// PC (`"C:\...\XI Pattern Master.exe" --minimized`), or this one.
func oldFolder(started, open string) string {
	var folders []string
	if open != "" {
		folders = append(folders, filepath.Dir(open))
	}
	if _, rest, ok := strings.Cut(started, `"`); ok {
		exe, _, _ := strings.Cut(rest, `"`)
		folders = append(folders, filepath.Dir(exe))
	}
	if exe, err := os.Executable(); err == nil {
		folders = append(folders, filepath.Dir(exe))
	}
	for _, f := range folders {
		if _, err := os.Stat(filepath.Join(f, settings)); err == nil {
			return f
		}
	}
	return ""
}

// closeOldApp ends it without its goodbye, which switches every light off: this way they hold their look.
func closeOldApp() bool {
	return exec.Command("taskkill", "/F", "/IM", oldAppName+".exe").Run() == nil
}

// asAdmin runs this program again with administrator rights and waits for it.
func asAdmin(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	list := make([]string, len(args))
	for i, a := range args {
		if strings.ContainsAny(a, " \t") {
			a = `"` + a + `"`
		}
		list[i] = quote(a)
	}
	// PowerShell's Start-Process is the short way to ask Windows for permission and get the result back
	script := fmt.Sprintf("$ErrorActionPreference='Stop'; $p = Start-Process -FilePath %s -ArgumentList %s -Verb RunAs -WindowStyle Hidden -Wait -PassThru; exit $p.ExitCode",
		quote(exe), strings.Join(list, ","))
	if err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script).Run(); err != nil {
		if b, e := os.ReadFile(failure()); e == nil {
			return errors.New(string(b))
		}
		return errors.New("Windows didn't give permission")
	}
	return nil
}

// failure is where the administrator half leaves what went wrong: its window isn't shown.
func failure() string { return filepath.Join(os.Getenv("ProgramData"), "xi-lighting-install.txt") }

func waitForPage() error {
	client := &http.Client{Timeout: 3 * time.Second}
	for range 30 {
		if res, err := client.Get(pageURL + "/state"); err == nil {
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if strings.Contains(string(b), `"version"`) {
				return nil
			}
		}
		time.Sleep(time.Second)
	}
	return errors.New("XI Lighting was installed but doesn't answer")
}

func installAsAdmin(root, old string) (err error) {
	os.Remove(failure())
	defer func() {
		if err != nil {
			os.WriteFile(failure(), []byte(err.Error()), 0o644)
		}
	}()
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if err := removeService(m); err != nil {
		return err
	}
	if err := copyIn(root, old); err != nil {
		return err
	}
	if err := protect(root); err != nil {
		return err
	}
	exe := filepath.Join(root, keeper.Name())
	s, err := m.CreateService(serviceName, exe, mgr.Config{DisplayName: "XI Lighting", Description: "Plays the lights at the venue, worked from XI Venue Management.",
		StartType: mgr.StartAutomatic, ServiceStartName: account}, "service", "-root", root)
	if err != nil {
		return fmt.Errorf("adding the service: %w", err)
	}
	defer s.Close()
	again := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := errors.Join(s.SetRecoveryActions([]mgr.RecoveryAction{again, again, again}, 60), s.SetRecoveryActionsOnNonCrashFailures(true)); err != nil {
		return err
	}
	if err := openFirewall(); err != nil {
		return err
	}
	shortcut := filepath.Join(os.Getenv("PUBLIC"), "Desktop", "XI Lighting.url")
	if err := os.WriteFile(shortcut, []byte("[InternetShortcut]\r\nURL="+pageURL+"\r\n"), 0o644); err != nil {
		return err
	}
	return s.Start()
}

func removeService(m *mgr.Mgr) error {
	s, err := m.OpenService(serviceName)
	if err != nil {
		return nil // not there
	}
	defer s.Close()
	s.Control(svc.Stop)
	for range 40 {
		if q, err := s.Query(); err != nil || q.State == svc.Stopped {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	return s.Delete()
}

// copyIn puts the program in place, and the old app's settings and media where there are none yet.
func copyIn(root, old string) error {
	if err := os.MkdirAll(filepath.Join(root, "media"), 0o755); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if to := filepath.Join(root, keeper.Name()); !strings.EqualFold(exe, to) {
		if err := copyFile(exe, to); err != nil {
			return err
		}
	}
	os.Remove(filepath.Join(root, "versions.json")) // what's being installed is what should run
	ffmpeg := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
	if _, err := os.Stat(ffmpeg); err == nil && !strings.EqualFold(filepath.Dir(exe), root) {
		if err := copyFile(ffmpeg, filepath.Join(root, "ffmpeg.exe")); err != nil {
			return err
		}
	}
	if old == "" || strings.EqualFold(old, root) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(root, settings)); err != nil {
		if err := copyFile(filepath.Join(old, settings), filepath.Join(root, settings)); err != nil {
			return err
		}
	}
	files, _ := os.ReadDir(filepath.Join(old, "media"))
	for _, f := range files {
		to := filepath.Join(root, "media", f.Name())
		if _, err := os.Stat(to); err != nil && f.Type().IsRegular() {
			if err := copyFile(filepath.Join(old, "media", f.Name()), to); err != nil {
				return err
			}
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
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func command(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// protect lets only the service and administrators change the folder; people may add to the media folder. The groups go
// by number, because their names differ by language.
func protect(root string) error {
	const system, admins, localService, users = "*S-1-5-18", "*S-1-5-32-544", "*S-1-5-19", "*S-1-5-32-545"
	const all = ":(OI)(CI)"
	return errors.Join(
		command("icacls", root, "/inheritance:r", "/grant:r", system+all+"F", admins+all+"F", localService+all+"M"),
		command("icacls", filepath.Join(root, "media"), "/grant", users+all+"M"),
	)
}

const rule = "XI Lighting"

// openFirewall lets the light boxes, consoles, CDJs and Ableton be heard, and phones on the same network open the backup page.
func openFirewall() error {
	exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+rule).Run()
	add := func(protocol, ports string) error {
		return command("netsh", "advfirewall", "firewall", "add", "rule", "name="+rule, "dir=in", "action=allow", "protocol="+protocol, "localport="+ports, "remoteip=localsubnet")
	}
	return errors.Join(add("UDP", "6454,20808,50000-50002"), add("TCP", "8787"))
}

func uninstall(root string) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return asAdmin([]string{"uninstall", "-root", root})
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+rule).Run()
	os.Remove(filepath.Join(os.Getenv("PUBLIC"), "Desktop", "XI Lighting.url"))
	return removeService(m)
}

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"syscall"

	"overspan/internal/server"
	"overspan/internal/win32"
)

const usageText = `Overspan: use other devices as extra monitors for this computer.

Usage:
  overspan [serve] [--port 7940] [--open] [--no-tray]
  overspan doctor            check what works on this computer
  overspan outputs           list monitors in the current layout
  overspan install-firewall  let viewers through Windows Firewall on private
                             networks (asks for administrator)
  overspan version

Started without a command (say, from Explorer), it serves and opens the
dashboard. Then open http://localhost:7940/admin on this computer, and the
address it shows on the other device.

Extra monitors need the Virtual Display Driver:
  ` + server.VDDURL + `
`

var stopSignals = []os.Signal{os.Interrupt}

var marks = map[string]string{"ok": "✓", "warn": "!", "fail": "✗"}

var (
	attachConsole = win32.NewProc(win32.Kernel32, "AttachConsole")
	getStdHandle  = win32.NewProc(win32.Kernel32, "GetStdHandle")
)

// setupProcess runs first. The exe is built for the GUI subsystem, so a
// double click opens no console window: then it serves, opens the dashboard
// and logs to a file. From a terminal it attaches to that terminal's
// console, so commands print as usual.
func setupProcess(args []string) []string {
	win32.DPIAware()
	const attachParent = ^uintptr(0)                                      // ATTACH_PARENT_PROCESS
	if h := getStdHandle.Call(^uintptr(10)); h != 0 && h != ^uintptr(0) { // STD_OUTPUT_HANDLE: redirected already
		return args
	}
	if attachConsole.Call(attachParent) != 0 {
		if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			os.Stdout, os.Stderr = f, f
			log.SetOutput(f)
		}
		fmt.Println()
		return args
	}
	// Started from Explorer, the Start menu or a shortcut.
	if dir, err := os.UserCacheDir(); err == nil { // %LOCALAPPDATA%
		dir = filepath.Join(dir, "Overspan")
		os.MkdirAll(dir, 0o755)
		if f, err := os.Create(filepath.Join(dir, "overspan.log")); err == nil {
			os.Stdout, os.Stderr = f, f
			log.SetOutput(f)
		}
	}
	if len(args) == 0 {
		return []string{"serve", "--open"}
	}
	return args
}

func openURL(u string) {
	if err := win32.Open(u); err != nil {
		log.Printf("cannot open %s: %v", u, err)
	}
}

// platformCommand runs the commands only Windows has.
func platformCommand(cmd string, args []string) bool {
	switch cmd {
	case "install-firewall":
		installFirewall()
	default:
		return false
	}
	return true
}

// installFirewall adds an inbound rule for this exe on private and domain
// networks: TCP 7940 for viewers and UDP 7941 for discovery, whatever --port
// is. Public networks stay closed.
func installFirewall() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	args := fmt.Sprintf(`advfirewall firewall add rule name="%s" dir=in action=allow program="%s" enable=yes profile=private,domain`, server.FirewallRule, exe)
	fmt.Println("Adding the Windows Firewall rule (Windows asks for administrator):")
	fmt.Println("  netsh " + args)
	del := fmt.Sprintf(`advfirewall firewall delete rule name="%s"`, server.FirewallRule)
	win32.RunAsWait("netsh", del) // a rule for an older copy of the exe would linger
	code, err := win32.RunAsWait("netsh", args)
	switch {
	case err == syscall.Errno(1223): // ERROR_CANCELLED: the UAC prompt was declined
		fmt.Fprintln(os.Stderr, "Cancelled.")
		os.Exit(1)
	case err != nil:
		fmt.Fprintln(os.Stderr, "failed:", err)
		os.Exit(1)
	case code != 0:
		fmt.Fprintf(os.Stderr, "netsh failed (exit code %d)\n", code)
		os.Exit(1)
	}
	fmt.Println("Done. Devices on private networks can now reach Overspan.")
}

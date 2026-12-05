package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"overspan/internal/server"
	"overspan/internal/vcam"
)

const udevRule = `# Overspan: let the logged-in user create virtual input devices
KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"
`

const usageText = `Overspan: use other devices as extra monitors for this computer.

Usage:
  overspan [serve] [--port 7940] [--backend auto|hyprland|sway|x11|wlroots] [--open] [--no-tray]
  overspan doctor        check what works in this session
  overspan outputs       list monitors in the current layout
  overspan install-udev  allow touch, mouse and keyboard input and Android
                         devices on a USB cable (asks for sudo)
  overspan install-camera
                         add a virtual webcam, so an Android device's camera
                         can be used by apps here (asks for sudo)
  overspan version

Then open http://localhost:7940/admin on this computer, and the address it
shows on the other device.
`

var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM}

var marks = map[string]string{"ok": "\033[32m✓\033[0m", "warn": "\033[33m!\033[0m", "fail": "\033[31m✗\033[0m"}

func setupProcess(args []string) []string { return args }

func openURL(u string) {
	if cmd := exec.Command("xdg-open", u); cmd.Start() == nil {
		go cmd.Wait()
	}
}

// platformCommand runs the commands only Linux has.
func platformCommand(cmd string, args []string) bool {
	switch cmd {
	case "install-udev":
		installUdev()
	case "install-camera":
		installCamera()
	case "udev-rule": // for packaging/install.sh
		fmt.Print(server.UdevUSBRule())
	default:
		return false
	}
	return true
}

func installUdev() {
	const path = "/etc/udev/rules.d/70-overspan-uinput.rules"
	usbRule := server.UdevUSBRule()
	fmt.Println("Writing", path, "and", server.UdevUSBPath, "(needs sudo):")
	fmt.Print(udevRule, usbRule)
	cmd := exec.Command("sudo", "sh", "-c", `printf %s "$1" > "$2" && printf %s "$3" > "$4" && modprobe uinput && udevadm control --reload && udevadm trigger --name-match=uinput && udevadm trigger --subsystem-match=usb --action=change`,
		"sh", udevRule, path, usbRule, server.UdevUSBPath)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "failed:", err)
		os.Exit(1)
	}
	if err := os.WriteFile("/dev/null", nil, 0); err == nil {
		fmt.Println("Done. If input still fails, log out and back in once.")
	}
}

func installCamera() {
	if devs := vcam.List(); len(devs) > 0 {
		fmt.Printf("A virtual camera is already set up: “%s” (%s).\nChoose Webcam in the Overspan app, then pick that camera in your apps.\n", devs[0].Label, devs[0].Path)
		return
	}
	if !loopbackModuleExists() {
		fmt.Fprintln(os.Stderr, "The v4l2loopback kernel module is not installed. Install it first:")
		fmt.Fprintln(os.Stderr, "  "+server.LoopbackPackageHint())
		fmt.Fprintln(os.Stderr, "then run: overspan install-camera")
		os.Exit(1)
	}
	opts := ""
	if !server.HasLoopbackOptions() {
		opts = server.CameraOptions
		fmt.Println("Writing", server.CameraModulesPath, "and", server.CameraOptionsPath, "(needs sudo):")
		fmt.Print(opts)
	} else {
		fmt.Println("Writing", server.CameraModulesPath, "(needs sudo); keeping your existing v4l2loopback options.")
	}
	cmd := exec.Command("sudo", "sh", "-c", `echo v4l2loopback > "$1" && { [ -z "$2" ] || printf %s "$2" > "$3"; } && modprobe v4l2loopback`,
		"sh", server.CameraModulesPath, opts, server.CameraOptionsPath)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "failed:", err)
		os.Exit(1)
	}
	for i := 0; i < 20 && len(vcam.List()) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	devs := vcam.List()
	if len(devs) == 0 {
		fmt.Fprintln(os.Stderr, "The module loaded, but no virtual camera appeared. Check its options in /etc/modprobe.d.")
		os.Exit(1)
	}
	fmt.Printf("Done: “%s” (%s). It comes back by itself after a restart.\n", devs[0].Label, devs[0].Path)
	if !vcam.Writable(devs[0].Path) {
		fmt.Println("Overspan cannot write to it yet: sudo usermod -aG video $USER, then log out and back in.")
	}
}

// loopbackModuleExists looks for v4l2loopback among this kernel's modules.
func loopbackModuleExists() bool {
	for _, p := range []string{"modinfo", "/usr/sbin/modinfo", "/sbin/modinfo"} {
		if path, err := exec.LookPath(p); err == nil {
			return exec.Command(path, "v4l2loopback").Run() == nil
		}
	}
	return true // cannot tell: let modprobe say
}

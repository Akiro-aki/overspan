// Command overspan turns phones, tablets and other computers into extra
// monitors for a Linux desktop, over the local network, viewed in a browser.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"overspan/internal/input"
	"overspan/internal/server"
	"overspan/internal/vcam"
	"overspan/internal/vdisplay"
	"overspan/internal/web"
)

const udevRule = `# Overspan: let the logged-in user create virtual input devices
KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"
`

func usage() {
	fmt.Fprint(os.Stderr, `Overspan: use other devices as extra monitors for this computer.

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
`)
}

func main() {
	log.SetFlags(log.Ltime)
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		serve(args)
	case "doctor":
		doctor()
	case "outputs":
		b, note := vdisplay.Detect()
		outs, err := b.Outputs()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("backend: %s (%s)\n", b.Name(), note)
		for _, o := range outs {
			fmt.Printf("  %-16s %5dx%-5d at %d,%d  scale %.2f\n", o.Name, o.PxW, o.PxH, o.X, o.Y, o.Scale)
		}
	case "install-udev":
		installUdev()
	case "install-camera":
		installCamera()
	case "udev-rule": // for packaging/install.sh
		fmt.Print(server.UdevUSBRule())
	case "version":
		fmt.Println("overspan", server.Version)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7940, "TCP port for viewers (UDP port+1 answers discovery)")
	backend := fs.String("backend", "auto", "virtual monitor backend")
	open := fs.Bool("open", false, "open the dashboard in a browser")
	noTray := fs.Bool("no-tray", false, "no icon in the desktop's tray (connection requests still show as notifications)")
	fs.Parse(args)

	dash := fmt.Sprintf("http://localhost:%d/admin", *port)
	// Bind before creating input devices, so a second launch (say from the
	// app menu) just opens the dashboard of the instance already running.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		if *open {
			fmt.Println("Overspan is already running; opening its dashboard.")
			exec.Command("xdg-open", dash).Run()
			return
		}
		log.Fatalf("cannot listen on port %d: %v (is Overspan already running?)", *port, err)
	}
	srv, err := server.New(*port, web.FS(), *backend)
	if err != nil {
		log.Fatal(err)
	}
	if err := srv.ServeDiscovery(); err != nil {
		log.Printf("discovery off: %v", err)
	}
	if err := srv.ServeUSB(); err != nil {
		log.Printf("USB connections off: %v", err)
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go hs.Serve(ln)

	fmt.Printf("\nOverspan %s is running.\n  Dashboard (this computer): %s\n", server.Version, dash)
	for _, a := range srv.Addresses() {
		fmt.Printf("  Viewers (other devices):   %s\n", a)
	}
	fmt.Println()
	if *open {
		exec.Command("xdg-open", dash).Start()
	}

	quit := make(chan struct{}, 1)
	if what, err := srv.StartDesktop(!*noTray, func() {
		select {
		case quit <- struct{}{}:
		default:
		}
	}); err != nil {
		log.Printf("no tray icon or notifications: %v", err)
	} else if what != "" {
		log.Printf("desktop: %s", what)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sig:
	case <-quit:
	}
	fmt.Println("\nStopping: removing virtual monitors...")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Close()
	hs.Shutdown(ctx)
}

func doctor() {
	b, note := vdisplay.Detect()
	var injErr error
	if inj, err := input.Open(); err != nil {
		injErr = err
	} else {
		inj.Close()
	}
	marks := map[string]string{"ok": "\033[32m✓\033[0m", "warn": "\033[33m!\033[0m", "fail": "\033[31m✗\033[0m"}
	bad := false
	for _, c := range server.RunDoctor(b, note, injErr) {
		fmt.Printf(" %s %-26s %s\n", marks[c.Status], c.Name, c.Detail)
		if c.Fix != "" {
			fmt.Printf("   %-26s → %s\n", "", c.Fix)
		}
		bad = bad || c.Status == "fail"
	}
	if bad {
		os.Exit(1)
	}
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

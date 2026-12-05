// Command overspan turns phones, tablets and other computers into extra
// monitors for a Linux or Windows desktop, over the local network or a USB
// cable, viewed in a browser or the Overspan apps.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"overspan/internal/input"
	"overspan/internal/server"
	"overspan/internal/vdisplay"
	"overspan/internal/web"
)

func usage() { fmt.Fprint(os.Stderr, usageText) }

func main() {
	log.SetFlags(log.Ltime)
	args := setupProcess(os.Args[1:])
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
	case "version":
		fmt.Println("overspan", server.Version)
	case "help", "-h", "--help":
		usage()
	default:
		if !platformCommand(cmd, args) {
			usage()
			os.Exit(2)
		}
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
			openURL(dash)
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
		openURL(dash)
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
	signal.Notify(sig, stopSignals...)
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

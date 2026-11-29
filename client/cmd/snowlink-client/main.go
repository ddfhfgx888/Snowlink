// Command snowlink-client runs the client core as a daemon with the local control API.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"snowlink.local/client/app"
	"snowlink.local/client/ctl"
	"snowlink.local/client/engine"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "version":
		fmt.Println("snowlink-client", ctl.Version)
	case "run":
		run(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  snowlink-client run [--api 127.0.0.1:0] [--data-dir DIR] [--start] [--tun]
  snowlink-client version

run prints one JSON line {"api":"host:port","token":"..."} on stdout once the control API is up.`)
	os.Exit(2)
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	apiAddr := fs.String("api", "127.0.0.1:0", "control API listen address (loopback only)")
	dir := fs.String("data-dir", "", "data directory (default: user config dir/snowlink)")
	start := fs.Bool("start", false, "start the engine immediately with the stored settings")
	tun := fs.Bool("tun", false, "enable TUN for this run (needs privileges)")
	fs.Parse(args)
	if *dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			fatal(err)
		}
		*dir = filepath.Join(base, "snowlink")
	}
	a, err := app.New(app.Options{DataDir: *dir, Logf: func(l, m string) { fmt.Fprintf(os.Stderr, "%s %s\n", l, m) }})
	if err != nil {
		fatal(err)
	}
	srv, info, err := ctl.Listen(a, *apiAddr, *dir)
	if err != nil {
		fatal(err)
	}
	srv.TUNAllowed = canTUN
	b, _ := json.Marshal(info)
	fmt.Println(string(b))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.StartSubscriptionScheduler(ctx)
	if *start {
		var override *engine.Config
		if *tun {
			c := a.Settings()
			c.TUN.Enabled = true
			override = &c
		}
		if err := a.Start(ctx, override, -1); err != nil {
			fmt.Fprintln(os.Stderr, "start:", err)
		}
	}
	<-ctx.Done()
	fmt.Fprintln(os.Stderr, "shutting down")
	a.Close() // tears down TUN routes before exit
	srv.Close()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

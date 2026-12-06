// Command snowlink-server runs the snowlink server.
//
//	snowlink-server run  -c /etc/snowlink/server.json
//	snowlink-server uri  -c /etc/snowlink/server.json -host 203.0.113.7 [-user me]
//	snowlink-server genkey
//	snowlink-server check -c server.json
//	snowlink-server sub-url -c server.json            # adaptive subscription URL
//	snowlink-server sub -c server.json [-target clash|singbox|v2ray|plain] [-ua UA]
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	snowlink "snowlink.local/api"
	"snowlink.local/core/tlsx"
	"snowlink.local/server"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	cfgPath := fs.String("c", "/etc/snowlink/server.json", "config file")
	host := fs.String("host", "", "public address to put in the URI")
	user := fs.String("user", "", "user (default: all)")
	name := fs.String("name", "", "selfsign: DNS name or IP to put in the certificate")
	dir := fs.String("dir", ".", "selfsign: output directory for cert.pem and key.pem")
	target := fs.String("target", "", "sub: clash, singbox, v2ray or plain (default: from -ua)")
	ua := fs.String("ua", "", "sub: User-Agent to pick the format from")
	tun := fs.Bool("tun", false, "sub: add a tun inbound to the sing-box config")
	fs.Parse(os.Args[2:])
	action := ""
	if os.Args[1] == "hop-rules" && fs.NArg() > 0 { // "hop-rules add -c x" as well as "hop-rules -c x add"
		action = fs.Arg(0)
		fs.Parse(fs.Args()[1:])
	}
	switch os.Args[1] {
	case "genkey":
		fmt.Println(snowlink.GenerateKey())
	case "selfsign":
		if *name == "" {
			fmt.Fprintln(os.Stderr, "-name is required (a domain name, or the server IP)")
			os.Exit(2)
		}
		cert, key, err := tlsx.GenerateSelfSigned(*name)
		if err == nil {
			err = os.WriteFile(filepath.Join(*dir, "cert.pem"), cert, 0o644)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(*dir, "key.pem"), key, 0o600)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s and %s; `uri` will add the pin for clients\n", filepath.Join(*dir, "cert.pem"), filepath.Join(*dir, "key.pem"))
	case "check":
		if _, err := server.Load(*cfgPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("config ok")
	case "hop-rules": // hop-rules add|del -c cfg: iptables REDIRECT for udp_hop_ports (needs root)
		cfg, err := server.Load(*cfgPath)
		if err != nil {
			log.Fatal(err)
		}
		if cfg.UDPHopPorts == "" || cfg.UDPHopManual {
			return
		}
		if action != "add" && action != "del" {
			log.Fatal("usage: snowlink-server hop-rules add|del -c config.json")
		}
		server.HopRules(cfg, action == "add", log.Printf)
	case "uri":
		cfg, err := server.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if *host == "" {
			fmt.Fprintln(os.Stderr, "-host is required")
			os.Exit(2)
		}
		s, _ := server.New(cfg)
		for _, u := range cfg.Users {
			if *user != "" && u.Name != *user {
				continue
			}
			uri, _ := s.URI(u.Name, *host)
			fmt.Println(uri)
		}
	case "sub-url", "sub":
		cfg, err := server.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		s, _ := server.New(cfg)
		if os.Args[1] == "sub-url" {
			u, err := s.SubscriptionURL()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println(u)
			return
		}
		if cfg.Subscription == nil {
			fmt.Fprintln(os.Stderr, "no \"subscription\" section in the config")
			os.Exit(1)
		}
		t, ok := server.SubTarget(*target, *ua)
		if !ok {
			fmt.Fprintln(os.Stderr, "unknown -target; use clash, singbox, v2ray or plain")
			os.Exit(2)
		}
		nodes, err := s.SubscriptionNodes()
		var body []byte
		if err == nil {
			body, _, _, err = server.RenderSubscription(nodes, t, *tun)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Stdout.Write(body)
		if t == server.SubV2ray {
			fmt.Println()
		}
	case "run":
		cfg, err := server.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		// low-memory host: return memory to the OS early, GC a bit more often under load
		debug.SetGCPercent(50)
		if os.Getenv("GOMEMLIMIT") == "" {
			debug.SetMemoryLimit(int64(cfg.Limits.MemoryMB+256) << 20)
		}
		s, err := server.New(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := s.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		stopReload := watchReload(*cfgPath, s)
		defer stopReload()
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.Shutdown(ctx)
		cancel()
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: snowlink-server run|check|uri|sub|sub-url|genkey|selfsign|hop-rules add|del [-c config.json] [-host addr] [-user name] [-name cert-name -dir out]")
	os.Exit(2)
}

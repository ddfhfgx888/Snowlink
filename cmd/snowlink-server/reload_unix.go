//go:build !windows

package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"snowlink.local/server"
)

func watchReload(cfgPath string, s *server.Server) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ch:
				nc, err := server.Load(cfgPath)
				if err != nil {
					log.Printf("E reload %s: %v", cfgPath, err)
					continue
				}
				if err := s.Reload(nc); err != nil {
					log.Printf("E reload apply: %v", err)
				}
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

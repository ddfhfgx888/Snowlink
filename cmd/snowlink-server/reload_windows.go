//go:build windows

package main

import "snowlink.local/server"

func watchReload(string, *server.Server) func() { return func() {} }

//go:build !windows

package main

import "os"

// canTUN: creating a TUN on Linux needs root (or CAP_NET_ADMIN, which we cannot cheaply probe here);
// on Android the fd comes from VpnService and this binary is not used.
func canTUN() bool { return os.Geteuid() == 0 }

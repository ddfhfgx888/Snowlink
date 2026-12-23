//go:build !windows

package server

import "syscall"

var errAcceptNoMem error = syscall.ENOBUFS

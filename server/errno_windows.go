//go:build windows

package server

import "syscall"

var (
	errConnRefused = syscall.Errno(10061) // WSAECONNREFUSED
	errNetUnreach  = syscall.Errno(10051) // WSAENETUNREACH
	errHostUnreach = syscall.Errno(10065) // WSAEHOSTUNREACH
)

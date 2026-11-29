//go:build windows

package main

import "golang.org/x/sys/windows"

func canTUN() bool { return windows.GetCurrentProcessToken().IsElevated() }

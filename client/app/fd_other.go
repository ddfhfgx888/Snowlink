//go:build !unix

package app

func closeFD(int) {}

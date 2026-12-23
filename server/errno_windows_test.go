package server

import "syscall"

var errAcceptNoMem error = syscall.EMFILE

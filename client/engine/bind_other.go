//go:build !linux && !windows

package engine

// On Android the Protect hook does the job; on Windows bind_windows.go (not yet written) binds the
// physical interface. Elsewhere there is nothing to do.
func (e *Engine) refreshPhysicalIf(string) {}

func (e *Engine) bindPhysical(fd uintptr, network string) error { return nil }

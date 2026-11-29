// Vendored from github.com/apernet/hysteria core/v2 v2.13.0 (MIT License, Copyright 2023 Toby),
// see core/cc/LICENSE-hysteria. Modified only in import paths.

package bbr

import "github.com/apernet/quic-go/monotime"

// A Clock returns the current time
type Clock interface {
	Now() monotime.Time
}

// DefaultClock implements the Clock interface using the Go stdlib clock.
type DefaultClock struct{}

var _ Clock = DefaultClock{}

// Now gets the current time
func (DefaultClock) Now() monotime.Time {
	return monotime.Now()
}

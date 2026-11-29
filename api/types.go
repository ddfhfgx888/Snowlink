package snowlink

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrClosed = errors.New("snowlink: client closed")
	ErrNoPath = errors.New("snowlink: no usable path")
	ErrAuth   = errors.New("snowlink: server rejected or certificate mismatch")
)

// DialError reports that the server could not reach the target.
type DialError struct {
	Target string
	Code   uint8 // 1 resolve, 2 refused, 3 timeout, 4 unreachable, 5 forbidden, 6 internal
	Msg    string
}

func (e *DialError) Error() string {
	return fmt.Sprintf("snowlink: server failed to reach %s (code %d): %s", e.Target, e.Code, e.Msg)
}

// UDPConn is one UDP association through the server.
type UDPConn interface {
	WriteTo(p []byte, target string) (int, error)
	ReadFrom(p []byte) (n int, from string, err error)
	SetReadDeadline(t time.Time) error
	Close() error
}

// State is the overall client state.
type State int

const (
	StateIdle State = iota
	StateConnecting
	StateReady
	StateDegraded
	StateNoPath
	StateClosed
)

func (s State) String() string {
	return [...]string{"idle", "connecting", "ready", "degraded", "no_path", "closed"}[s]
}

// LogLevel of an Observer log line.
type LogLevel int

const (
	LogDebug LogLevel = iota
	LogInfo
	LogWarn
	LogError
)

// Observer receives asynchronous notifications. Methods are called serially
// from one internal goroutine and must not block.
type Observer interface {
	OnState(s State)
	OnPath(h PathHealth)
	OnLog(level LogLevel, msg string)
}

// PathHealth describes one endpoint.
type PathHealth struct {
	Endpoint  string
	Score     int
	UDPState  string
	UDPScore  int
	RTT       time.Duration
	MinRTT    time.Duration
	Conns     int
	Policed   bool
	NextProbe time.Time
}

// Stats is a snapshot of client counters.
type Stats struct {
	UpBytes, DownBytes  uint64
	UpRate, DownRate    uint64
	ActiveStreams       int
	ActiveUDP           int
	TCPConns, QUICConns int
	Mode                string
	Congestion          string
	Hedges, HedgeWins   int // hedged opens sent / hedged opens that won
}

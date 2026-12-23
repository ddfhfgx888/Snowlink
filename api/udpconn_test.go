package snowlink

import (
	"net"
	"testing"
	"time"

	"snowlink.local/core/frame"
)

// A read deadline that expires in the middle of a record must not lose the
// bytes already read, or every later datagram is misparsed.
func TestUDPReadDeadlineKeepsRecordBoundary(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	u := newUDPConn(&Client{}, pipeStream{a})
	rec, _ := frame.AppendAddr([]byte{0, 0}, "1.2.3.4:53")
	rec = append(rec, "hello"...)
	rec[1] = byte(len(rec) - 2)
	go b.Write(rec[:4])
	u.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, 64)
	if _, _, err := u.ReadFrom(buf); err == nil {
		t.Fatal("half a record returned")
	}
	u.SetReadDeadline(time.Now().Add(2 * time.Second))
	go b.Write(rec[4:])
	n, from, err := u.ReadFrom(buf)
	if err != nil || from != "1.2.3.4:53" || string(buf[:n]) != "hello" {
		t.Fatalf("after the deadline: %q %q %v", buf[:n], from, err)
	}
}

//go:build !linux

package sockopt

import "net"

func TuneServer(c net.Conn, cc string, notsentLowat int) {}

type Info struct {
	RTTus, MinRTTus uint32
	Retrans         uint32
	SegsOut         uint32
	DeliveryRate    uint64
	Cwnd            uint32
}

func GetInfo(c net.Conn) (Info, bool) { return Info{}, false }

package inbound

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

var socksUDPPool = sync.Pool{New: func() any { b := make([]byte, 65535); return &b }}

type socksServer struct {
	ln         net.Listener
	h          Handler
	user, pass string
	wg         sync.WaitGroup
}

// ListenSOCKS starts a SOCKS5 server (CONNECT and UDP ASSOCIATE).
func ListenSOCKS(addr string, h Handler, user, pass string) (Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &socksServer{ln: ln, h: h, user: user, pass: pass}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s, nil
}

func (s *socksServer) Addr() net.Addr { return s.ln.Addr() }
func (s *socksServer) Close() error   { return s.ln.Close() }

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

const (
	repOK           = 0
	repFailure      = 1
	repNotAllowed   = 2
	repNetUnreach   = 3
	repHostUnreach  = 4
	repRefused      = 5
	repTTL          = 6
	repCmdUnsupp    = 7
	repAtypeUnsupp  = 8
	cmdConnect      = 1
	cmdUDPAssociate = 3
)

func (s *socksServer) serve(raw net.Conn) {
	defer raw.Close()
	raw.SetDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReader(raw)
	c := &bufConn{raw, br}
	if err := s.handshake(c); err != nil {
		return
	}
	cmd, dest, err := readRequest(br)
	if err != nil {
		if errors.Is(err, errAtype) {
			reply(raw, repAtypeUnsupp, nil)
		}
		return
	}
	switch cmd {
	case cmdConnect:
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		remote, err := s.h.DialTCP(ctx, dest, raw.RemoteAddr().String())
		cancel()
		if err != nil {
			reply(raw, repForError(err), nil)
			return
		}
		reply(raw, repOK, &net.TCPAddr{IP: net.IPv4zero})
		raw.SetDeadline(time.Time{})
		Relay(c, remote)
	case cmdUDPAssociate:
		s.udpAssociate(c)
	default:
		reply(raw, repCmdUnsupp, nil)
	}
}

func repForError(err error) byte {
	var ne net.Error
	switch {
	case err == nil:
		return repOK
	case errors.Is(err, ErrBlockedMarker) || err.Error() == "engine: connection blocked by rule":
		return repNotAllowed
	case errors.As(err, &ne) && ne.Timeout():
		return repTTL
	}
	return repHostUnreach
}

// ErrBlockedMarker can be wrapped by handlers to signal a rule block.
var ErrBlockedMarker = errors.New("blocked")

func (s *socksServer) handshake(c *bufConn) error {
	var h [2]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil || h[0] != 5 {
		return errors.New("bad socks version")
	}
	methods := make([]byte, h[1])
	if _, err := io.ReadFull(c.r, methods); err != nil {
		return err
	}
	want := byte(0x00)
	if s.user != "" || s.pass != "" {
		want = 0x02
	}
	ok := false
	for _, m := range methods {
		if m == want {
			ok = true
		}
	}
	if !ok {
		c.Conn.Write([]byte{5, 0xff})
		return errors.New("no acceptable auth method")
	}
	if _, err := c.Conn.Write([]byte{5, want}); err != nil {
		return err
	}
	if want == 0x02 {
		var v [1]byte
		if _, err := io.ReadFull(c.r, v[:]); err != nil || v[0] != 1 {
			return errors.New("bad auth version")
		}
		ul, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		u := make([]byte, ul)
		if _, err := io.ReadFull(c.r, u); err != nil {
			return err
		}
		pl, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		p := make([]byte, pl)
		if _, err := io.ReadFull(c.r, p); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(u, []byte(s.user)) != 1 || subtle.ConstantTimeCompare(p, []byte(s.pass)) != 1 {
			_, _ = c.Conn.Write([]byte{1, 1})
			return errors.New("auth failed")
		}
		if _, err := c.Conn.Write([]byte{1, 0}); err != nil {
			return err
		}
	}
	return nil
}

var errAtype = errors.New("unsupported address type")

func readAddr(r *bufio.Reader, atyp byte) (string, error) {
	var host string
	switch atyp {
	case 1:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		host = netip.AddrFrom4(b).String()
	case 4:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		host = netip.AddrFrom16(b).String()
	case 3:
		l, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		host = string(b)
	default:
		return "", errAtype
	}
	var p [2]byte
	if _, err := io.ReadFull(r, p[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(p[:])))), nil
}

func readRequest(r *bufio.Reader) (cmd byte, dest string, err error) {
	var h [4]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	if h[0] != 5 {
		return 0, "", errors.New("bad version")
	}
	dest, err = readAddr(r, h[3])
	return h[1], dest, err
}

func appendAddr(b []byte, hostport string) []byte {
	host, ps, _ := net.SplitHostPort(hostport)
	port, _ := strconv.Atoi(ps)
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Is4() {
			a := ip.As4()
			b = append(append(b, 1), a[:]...)
		} else {
			a := ip.As16()
			b = append(append(b, 4), a[:]...)
		}
	} else {
		b = append(append(b, 3, byte(len(host))), host...)
	}
	return binary.BigEndian.AppendUint16(b, uint16(port))
}

func reply(c net.Conn, rep byte, bind net.Addr) {
	b := []byte{5, rep, 0}
	if ta, ok := bind.(*net.TCPAddr); ok {
		b = appendAddr(b, ta.String())
	} else if ua, ok := bind.(*net.UDPAddr); ok {
		b = appendAddr(b, ua.String())
	} else {
		b = append(b, 1, 0, 0, 0, 0, 0, 0)
	}
	c.Write(b)
}

func (s *socksServer) udpAssociate(c *bufConn) {
	local := c.LocalAddr().(*net.TCPAddr)
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP})
	if err != nil {
		reply(c, repFailure, nil)
		return
	}
	defer pc.Close()
	clientIP := c.RemoteAddr().(*net.TCPAddr).IP
	var mu sync.Mutex
	var clientAddr *net.UDPAddr
	sess, err := s.h.OpenUDP(context.Background(), c.RemoteAddr().String(), func(from string, p []byte) {
		mu.Lock()
		ca := clientAddr
		mu.Unlock()
		if ca == nil {
			return
		}
		out := appendAddr([]byte{0, 0, 0}, from)
		pc.WriteToUDP(append(out, p...), ca)
	})
	if err != nil {
		reply(c, repFailure, nil)
		return
	}
	defer sess.Close()
	reply(c, repOK, pc.LocalAddr())
	c.SetDeadline(time.Time{})

	go func() {
		bp := socksUDPPool.Get().(*[]byte)
		defer socksUDPPool.Put(bp)
		buf := *bp
		for {
			n, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if !from.IP.Equal(clientIP) {
				continue // only the associating client may use the relay
			}
			if n < 7 || buf[2] != 0 { // fragments unsupported
				continue
			}
			dest, consumed, err := parseAddrSlice(buf[4:n], buf[3])
			if err != nil {
				continue
			}
			payload := buf[4+consumed : n]
			mu.Lock()
			if clientAddr == nil {
				clientAddr = from
			}
			mu.Unlock()
			sess.Send(dest, payload)
		}
	}()
	// the association lives as long as the control connection
	io.Copy(io.Discard, c)
}

func parseAddrSlice(b []byte, atyp byte) (string, int, error) {
	var host string
	var off int
	switch atyp {
	case 1:
		if len(b) < 6 {
			return "", 0, io.ErrUnexpectedEOF
		}
		host = netip.AddrFrom4([4]byte(b[:4])).String()
		off = 4
	case 4:
		if len(b) < 18 {
			return "", 0, io.ErrUnexpectedEOF
		}
		host = netip.AddrFrom16([16]byte(b[:16])).String()
		off = 16
	case 3:
		if len(b) < 1 {
			return "", 0, io.ErrUnexpectedEOF
		}
		l := int(b[0])
		if len(b) < 1+l+2 {
			return "", 0, io.ErrUnexpectedEOF
		}
		host = string(b[1 : 1+l])
		off = 1 + l
	default:
		return "", 0, errAtype
	}
	port := binary.BigEndian.Uint16(b[off : off+2])
	return net.JoinHostPort(host, strconv.Itoa(int(port))), off + 2, nil
}

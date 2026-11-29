package server

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// UDP port hopping (Hysteria 2 style), server side.
//
// The server still listens on one UDP port; a kernel REDIRECT rule sends
// the whole hopping range to it, and clients change port (and their own
// source port) every ~30 s. With udp_hop_ports set the server:
//   - adds the iptables/ip6tables REDIRECT rules at start and removes them
//     at stop (unless udp_hop_manual is set);
//   - turns off UDP GSO for its QUIC sockets: in the test bench, GSO batches
//     on REDIRECTed flows cut a 100 Mbit/s link to 7-9 Mbit/s, and turning
//     GSO off restored ~75 Mbit/s for about 4 % more CPU (BENCHMARK.md §10);
//   - puts the range into share links (udp=443,20000-20100), which turns
//     hopping on in clients.

func parseHopRange(s string) (lo, hi int, err error) {
	a, b, ok := strings.Cut(strings.ReplaceAll(strings.TrimSpace(s), ":", "-"), "-")
	if !ok {
		return 0, 0, fmt.Errorf("udp_hop_ports %q: want a range like 20000-20100", s)
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(a))
	hi, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || lo <= 0 || hi > 65535 || hi <= lo {
		return 0, 0, fmt.Errorf("udp_hop_ports %q: bad range", s)
	}
	return lo, hi, nil
}

type hopRules struct {
	s     *Server
	rules [][]string // rules this process added (removed again at Close)
}

func (h *hopRules) Close() error {
	for _, r := range h.rules {
		exec.Command(r[0], append([]string{"-t", "nat", "-D"}, r[1:]...)...).Run()
	}
	h.rules = nil
	return nil
}

func hopRuleSpecs(cfg *Config) [][]string {
	lo, hi, err := parseHopRange(cfg.UDPHopPorts)
	if err != nil || len(cfg.ListenUDP) == 0 {
		return nil
	}
	to := strconv.Itoa(portOf(cfg.ListenUDP[0]))
	var out [][]string
	for _, bin := range []string{"iptables", "ip6tables"} {
		out = append(out, []string{bin, "PREROUTING", "-p", "udp", "--dport", fmt.Sprintf("%d:%d", lo, hi), "-j", "REDIRECT", "--to-ports", to})
	}
	return out
}

// HopRules adds (add=true) or removes the REDIRECT rules for udp_hop_ports.
// It needs root/CAP_NET_ADMIN; the systemd unit runs it privileged before
// and after the (unprivileged) server: "snowlink-server hop-rules add|del".
// It returns the rules it added; a rule that already exists is left alone.
func HopRules(cfg *Config, add bool, logf func(string, ...any)) [][]string {
	var added [][]string
	for _, r := range hopRuleSpecs(cfg) {
		bin, spec := r[0], r[1:]
		exists := exec.Command(bin, append([]string{"-t", "nat", "-C"}, spec...)...).Run() == nil
		switch {
		case add && exists:
			logf("udp hop: %s rule already present", bin)
		case add:
			if out, err := exec.Command(bin, append([]string{"-t", "nat", "-A"}, spec...)...).CombinedOutput(); err != nil {
				logf("udp hop: could not add the %s rule (%v %s); add it yourself: %s -t nat -A %s", bin, err, strings.TrimSpace(string(out)), bin, strings.Join(spec, " "))
				continue
			}
			added = append(added, r)
			logf("udp hop: %s -t nat -A %s", bin, strings.Join(spec, " "))
		case exists:
			exec.Command(bin, append([]string{"-t", "nat", "-D"}, spec...)...).Run()
			logf("udp hop: removed the %s rule", bin)
		}
	}
	return added
}

// startHop must run before the QUIC sockets are opened (GSO is decided per socket).
func (s *Server) startHop() *hopRules {
	h := &hopRules{s: s}
	os.Setenv("QUIC_GO_DISABLE_GSO", "true")
	switch {
	case s.cfg.UDPHopManual:
		s.logf(1, "udp hop %s: REDIRECT rules left to you (udp_hop_manual)", s.cfg.UDPHopPorts)
	case os.Geteuid() != 0:
		// e.g. the systemd unit (DynamicUser): its privileged ExecStartPre /
		// ExecStopPost run "hop-rules add/del" instead
		s.logf(1, "udp hop %s: not root, expecting the REDIRECT rules from 'snowlink-server hop-rules add'", s.cfg.UDPHopPorts)
	default:
		h.rules = HopRules(s.cfg, true, func(f string, a ...any) { s.logf(1, f, a...) })
	}
	return h
}

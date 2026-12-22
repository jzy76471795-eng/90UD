package main

import (
	"flag"
	"net"
	"time"
)

var discoverLAN = flag.Bool("direct-local-discovery", false, "agree to paired private candidates on a verified local subnet")

const observedLANHeader = "X-Relay-Local-Discovery"
const reoffer6Header = "X-Relay-Reoffer6"

type borrowed6 struct{ *net.UDPConn }

func (c borrowed6) Close() error { return c.SetDeadline(time.Now()) }
func exact6(c *net.UDPConn, o *peer6Offer) bool {
	l, lok := c.LocalAddr().(*net.UDPAddr)
	r, rok := c.RemoteAddr().(*net.UDPAddr)
	return lok && rok && l.AddrPort() == o.Local && r.AddrPort() == o.Peer
}
func (e *edgeClient) dial6(f pilotFence, o *peer6Offer) (*net.UDPConn, error) {
	local := net.UDPAddrFromAddrPort(o.Local)
	if reuseMappingEnabled {
		if c := e.takeMapping(f, local.IP); c != nil {
			if exact6(c, o) {
				return c, nil
			}
			c.Close()
		}
	}
	return net.DialUDP("udp6", local, net.UDPAddrFromAddrPort(o.Peer))
}

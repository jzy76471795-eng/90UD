package main

import (
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func TestOLocalDiscovery(t *testing.T) {
	prior := *discoverLAN
	defer func() { *discoverLAN = prior }()
	*discoverLAN = true
	c, a, b := newApprovedLANFixture()
	a.localSlot, b.localSlot = newLANPort(), newLANPort()
	if _, ok := c.observedPair(a, b); ok {
		t.Fatal("pinned list bypass")
	}
	c.lanEndpoints = nil
	x, ok := c.autoLANPair(a, b)
	y, ok2 := c.autoLANPair(b, a)
	if !ok || !ok2 || x.Local != y.Peer || x.Peer != y.Local {
		t.Fatal("asymmetry")
	}
	h := http.Header{}
	h.Set(observedLANHeader, "v1")
	h.Set(peerAutoHeader, a.directIngress.String())
	if !observedPrivate(h, a.directIngress) || observedPrivate(h, b.directIngress) {
		t.Fatal("ingress")
	}
	h.Add(observedLANHeader, "v1")
	if observedPrivate(h, a.directIngress) {
		t.Fatal("duplicate")
	}
	for _, mode := range []string{"same", "unilateral", "subnet", "explicit", "legacy", "disabled"} {
		before := b.directIngress
		switch mode {
		case "same":
			b.directIngress = a.directIngress
		case "unilateral":
			b.localSlot = 0
		case "subnet":
			b.directIngress = netip.MustParseAddr("10.2.2.1")
		case "explicit":
			b.directLAN = true
		case "legacy":
			b.peerOnly = false
		case "disabled":
			*discoverLAN = false
		}
		if _, ok := c.autoLANPair(a, b); ok {
			t.Fatal(mode)
		}
		b.directIngress, b.localSlot, b.directLAN, b.peerOnly, *discoverLAN = before, newLANPort(), false, true, true
	}
}
func TestOReoffer6(t *testing.T) {
	_, a, b := newApprovedLANFixture()
	a.reoffer6, b.reoffer6 = true, true
	now := time.Now()
	expiry := now.Add(5 * time.Second)
	q := directSignalRequest{Scope: 1, Epoch: 2}
	old := &directSignalingPair{actors: [2]directActor{{session: 1}, {session: 2}}}
	old.ip6.init(a, b, 0, now)
	old.ip6.selected = true
	if !old.hint6(a, b, 0, q, now, expiry, true) {
		t.Fatal("save")
	}
	n := &directSignalingPair{actors: old.actors}
	if n.hint6(a, b, 0, q, now, expiry, false) {
		t.Fatal("same epoch")
	}
	q.Epoch++
	n.actors[0].context++
	if n.hint6(a, b, 0, q, now, expiry, false) {
		t.Fatal("context")
	}
	n.actors = old.actors
	if n.hint6(a, b, 0, q, now.Add(2*time.Second), expiry, false) {
		t.Fatal("timeout")
	}
	if !n.hint6(b, a, 1, q, now, expiry, false) || n.ip6.endpoints != old.ip6.endpoints || n.ip6.key == old.ip6.key || n.ip6.receipts == old.ip6.receipts || n.ip6.selected {
		t.Fatal("fresh proof required")
	}
	q.Check6 = old.ip6.receipts[1]
	if o, ok := n.select6(q, a, b, 0, now); o == nil || ok || n.ip6.confirmations[0] {
		t.Fatal("old receipt")
	}
}

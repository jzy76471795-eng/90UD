package partywss

import (
	"testing"
	"time"
)

func TestHeartbeatWindow(t *testing.T) {
	var p pingWindow
	base := time.Now()
	for i := 0; i < 10; i++ {
		p.start = base.Add(time.Duration(i) * time.Second)
		p.ack(p.start.Add(time.Duration(20+10*(i%2)) * time.Millisecond))
	}
	h := p.summary(base.Add(10 * time.Second))
	if h.Samples != 8 || h.RTT != 25*time.Millisecond || h.Jitter != 10*time.Millisecond || h.Late != 0 {
		t.Fatal("heartbeat smoothing")
	}
	p.start = base.Add(10 * time.Second)
	if p.summary(base.Add(12*time.Second)).Late != 1 {
		t.Fatal("missing pong not reflected")
	}
}

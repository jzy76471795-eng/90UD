package partywss

import (
	"context"
	"crypto/rand"
	"github.com/gorilla/websocket"
	"time"
)

// Only the temporary mutually authenticated comparison stream calls this.
// No application traffic or game receipts enter the timing channel.
func (c *Conn) OpeningSamples(ctx context.Context) Heartbeat {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	var next time.Time
	for n := 0; n < 4; {
		select {
		case <-ctx.Done():
			return Heartbeat{}
		case <-c.done:
			return Heartbeat{}
		case now := <-tick.C:
			if now.Before(next) {
				continue
			}
			c.probeMu.Lock()
			if c.pending != "" {
				c.probeMu.Unlock()
				continue
			}
			var challenge [16]byte
			if _, err := rand.Read(challenge[:]); err != nil {
				c.probeMu.Unlock()
				return Heartbeat{}
			}
			c.pending = string(challenge[:])
			c.pings.start = time.Now()
			c.probeMu.Unlock()
			if c.ws.WriteControl(websocket.PingMessage, challenge[:], time.Now().Add(100*time.Millisecond)) != nil {
				return Heartbeat{}
			}
			n++
			next = now.Add(25 * time.Millisecond)
		}
	}
	for {
		if h := c.Heartbeat(); h.Samples >= 4 {
			return h
		}
		select {
		case <-ctx.Done():
			return Heartbeat{}
		case <-c.done:
			return Heartbeat{}
		case <-tick.C:
		}
	}
}

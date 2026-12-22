package partywss

import "time"

// Heartbeat is local to an authenticated connection. A late TCP pong is
// not evidence of the number of packets lost on the network.
type Heartbeat struct {
	RTT, Jitter   time.Duration
	Samples, Late int
	Last          time.Time
}
type pingWindow struct {
	start, last time.Time
	count       int
	values      [8]time.Duration
}

func (w *pingWindow) ack(at time.Time) {
	if w.start.IsZero() || at.Before(w.start) {
		return
	}
	w.values[w.count%len(w.values)] = at.Sub(w.start)
	w.count++
	w.last = at
	w.start = time.Time{}
}
func (w *pingWindow) summary(now time.Time) Heartbeat {
	h := Heartbeat{Last: w.last, Samples: min(w.count, len(w.values))}
	if h.Samples == 0 {
		return h
	}
	var prev time.Duration
	for n := 0; n < h.Samples; n++ {
		d := w.values[(w.count-1-n)%len(w.values)]
		h.RTT += d
		if n > 0 {
			h.Jitter += max(prev-d, d-prev)
		}
		if d >= probeInterval {
			h.Late++
		}
		prev = d
	}
	h.RTT /= time.Duration(h.Samples)
	h.Jitter /= time.Duration(max(1, h.Samples-1))
	if !w.start.IsZero() && now.Sub(w.start) >= probeInterval {
		h.Late++
	}
	return h
}
func (c *Conn) Heartbeat() Heartbeat {
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	return c.pings.summary(time.Now())
}

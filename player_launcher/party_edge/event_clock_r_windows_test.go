package main

import (
	"golang.org/x/sys/windows"
	"testing"
	"time"
)

func TestREventClock(t *testing.T) {
	var skew time.Duration
	var n int
	for i := 0; i < 10000; i++ {
		var f windows.Filetime
		windows.GetSystemTimePreciseAsFileTime(&f)
		a := eventTime(uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime))
		b := time.Now()
		if nativeClock().Before(a) {
			t.Fatal("event clock ordering")
		}
		if a.After(b) {
			n++
			skew = max(skew, a.Sub(b))
		}
	}
	t.Logf("precise stamp after subsequent Go time.Now: %d/10000 max delta %s", n, skew)
}

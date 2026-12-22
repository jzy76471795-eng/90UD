package main

import (
	"context"
	"time"
)

type renewBefore struct{}

func expediteRenewal(now, until, last time.Time) bool {
	left := until.Sub(now)
	return left > 0 && left < time.Second && (last.IsZero() || now.Sub(last) >= time.Second)
}
func (e *edgeClient) renewContext(ctx context.Context, until time.Time) context.Context {
	if e.cfg.peerOnly && expediteRenewal(time.Now(), until, time.Time{}) {
		return context.WithValue(ctx, renewBefore{}, until)
	}
	return ctx
}

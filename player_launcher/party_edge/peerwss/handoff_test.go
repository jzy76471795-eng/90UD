package partywss

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestOrderedHandoffNeverLeaksIntoGame(t *testing.T) {
	a, b := testConfigs(t)
	x, y := testPair(t, a, testListen(t, b))
	marker := "R00112233445566778899aabbccddeeff"
	if x.SendHandoff("invalid") == nil {
		t.Fatal("invalid accepted")
	}
	if x.Send([]byte(marker)) != nil || x.SendHandoff(marker) != nil || x.Send([]byte{5}) != nil {
		t.Fatal("send")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p, m, err := y.ReceiveOrdered(ctx)
	if err != nil || m != "" || !bytes.Equal(p, []byte(marker)) {
		t.Fatal("binary changed")
	}
	p, m, err = y.ReceiveOrdered(ctx)
	if err != nil || m != marker || p != nil {
		t.Fatal("marker treated as payload")
	}
	p, m, err = y.ReceiveOrdered(ctx)
	if err != nil || m != "" || !bytes.Equal(p, []byte{5}) {
		t.Fatal("sequence changed")
	}
}

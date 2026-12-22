package partypayload

import (
	"bytes"
	"testing"
	"time"
)

func TestPeerCompactSizesAndMix(t *testing.T) {
	a := openPair(t, testSecret(8), testRoute, 1200)
	b := openPair(t, testSecret(8), otherSide(testRoute), 1200)
	old := openPair(t, testSecret(8), otherSide(testRoute), 1200)
	for _, n := range []int{1, 8, 8, 17, 256, 257, 512, 1200, 8192, 8} {
		for _, media := range []bool{false, true} {
			raw := bytes.Repeat([]byte{byte(n)}, n)
			frames, err := a.EncodeCompact(raw, media)
			if err != nil {
				t.Fatal(err)
			}
			if n <= 256 && (len(frames) != 1 || len(frames[0]) != n+64) {
				t.Fatal("compact size")
			}
			if n > 256 && frames[0][4] != 2 {
				t.Fatal("must use full framing")
			}
			for j := len(frames) - 1; j >= 0; j-- {
				f := frames[j]
				if n <= 256 {
					if _, _, err := old.DecodeMedia(f, time.Now()); err == nil {
						t.Fatal("unnegotiated")
					}
				}
				data, tag, err := b.DecodeCompact(f, time.Now())
				if err != nil || j > 0 && (data != nil || tag) || j == 0 && (tag != media || !bytes.Equal(data, raw)) {
					t.Fatal("mixed mode")
				}
			}
			if _, _, err := b.DecodeCompact(frames[0], time.Now()); err == nil {
				t.Fatal("outer replay")
			}
		}
	}
}

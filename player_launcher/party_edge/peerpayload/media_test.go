package partypayload

import (
	"bytes"
	"testing"
	"time"
)

func TestMediaMixWithRawAndLegacy(t *testing.T) {
	key := testSecret(33)
	a := openPair(t, key, testRoute, 512)
	b := openPair(t, key, otherSide(testRoute), 512)
	legacy := openPair(t, key, otherSide(testRoute), 512)
	for i := 0; i < 8; i++ {
		data := bytes.Repeat([]byte{2, 8, 1, 3}, 700)
		media := i%2 == 0
		send := a.Encode
		if media {
			send = a.EncodeMedia
		}
		frames, err := send(data)
		if err != nil {
			t.Fatal(err)
		}
		for j := len(frames) - 1; j >= 0; j-- {
			if _, err := legacy.Decode(frames[j], time.Now()); media != (err != nil) {
				t.Fatal("legacy boundary")
			}
			got, tag, err := b.DecodeMedia(frames[j], time.Now())
			if err != nil || j > 0 && (got != nil || tag) || j == 0 && (!bytes.Equal(got, data) || tag != media) {
				t.Fatal("mixed wire")
			}
		}
		if _, _, err := b.DecodeMedia(frames[0], time.Now()); err == nil {
			t.Fatal("replay accepted")
		}
	}
}

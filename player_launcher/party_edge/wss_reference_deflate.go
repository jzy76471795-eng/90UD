package main

import (
	"net/http"

	ordered "90us.local/ordered-reliable"
)

// One hop, one ordered reference stream, one reset DEFLATE context. The
// normal reference decoder is the only consumer of the inflated bytes.
// Never install a reference stream as a new anchor or emit a receipt for it.
const referenceDeflateHeader = "X-Relay-Reference-Deflate"
const referenceDeflateProfile = "record-v1-single-v1"
const referenceDeflateToken = byte(0x72)

func referenceDeflateNegotiated(packet bool, headers http.Header) bool {
	profiles := headers.Values(ordered.Header)
	values := headers.Values(referenceDeflateHeader)
	return packet && len(profiles) == 1 && profiles[0] == ordered.Profile &&
		len(values) == 1 && values[0] == referenceDeflateProfile
}

func packWSSReference(stream []byte) []byte {
	if len(stream) == 0 || stream[0] > 1 {
		return nil
	}
	return packWSSToken(stream, referenceDeflateToken)
}

func unpackWSSReference(wire []byte) ([]byte, error) {
	stream, err := unpackWSSToken(wire, referenceDeflateToken)
	if err != nil || len(stream) == 0 || stream[0] > 1 {
		return nil, errWire
	}
	return stream, nil
}

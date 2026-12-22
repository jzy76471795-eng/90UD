package partypayload

import "time"

// EncodeCompactID reports the existing datagram number of a successfully
// encoded message. The pair's sequence allocation and wire format are unchanged.
func (p *Pair) EncodeCompactID(data []byte, media bool) ([][]byte, uint64, error) {
	frames, err := p.EncodeCompact(data, media)
	if err != nil {
		return nil, 0, err
	}
	h, err := parseHeader(frames[0])
	if err != nil {
		return nil, 0, ErrInvalidFrame
	}
	return frames, h.Datagram, nil
}

// DecodeCompactID exposes metadata only after authentication, replay checks
// and complete reassembly. Every fragment of one message has the same ID.
func (p *Pair) DecodeCompactID(frame []byte, at time.Time) ([]byte, bool, uint64, error) {
	data, media, err := p.DecodeCompact(frame, at)
	if err != nil || data == nil {
		return nil, false, 0, err
	}
	h, err := parseHeader(frame)
	if err != nil {
		return nil, false, 0, ErrInvalidFrame
	}
	return data, media, h.Datagram, nil
}

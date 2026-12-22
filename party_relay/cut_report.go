package main

// Endpoint reports are sent only on the negotiated authenticated control
// channel, never as native game bytes. IDs are the position in a direction's
// ordered transcript. Mismatch, loss and reordering conservatively veto reuse.
const (
	cutAutoProfile = "ordered-cut-auto-v1"
	cutUDPProfile  = "ordered-cut-udp-v1"
	cutWSSProfile  = "ordered-cut-wss-v1"
)

func cutProfile(s string) bool {
	return s == cutAutoProfile || s == cutUDPProfile || s == cutWSSProfile
}

type cutProof struct {
	Sent      uint64   `json:"sent"`
	Delivered uint64   `json:"delivered"`
	Out       [32]byte `json:"out"`
	In        [32]byte `json:"in"`
}

func (p cutProof) matches(q cutProof) bool {
	return p.Sent == q.Delivered && p.Delivered == q.Sent && p.Out == q.In && p.In == q.Out
}

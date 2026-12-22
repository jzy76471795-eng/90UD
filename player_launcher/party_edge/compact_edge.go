package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
)

func allowSteadyNames(path string, peerOnly bool, payload any) bool {
	if !*signalNames || !peerOnly || path != pilotSignalPath {
		return false
	}
	q, ok := payload.(pilotRequest)
	return ok && q.KnownAttempt != "" && q.Revision != 0 && q.TrialOf == 0 && q.RoomPhase == 0 && (q.Action == "probe" || q.Action == "consent")
}
func expandSteadyResponse(advertised bool, r *http.Response, body []byte, payload, target any) ([]byte, error) {
	bad := errors.New("invalid compact signaling response")
	req, ok := payload.(pilotRequest)
	_, correct := target.(*pilotReply)
	if !advertised || !correct || !ok || !signalNameAgreed(r.Header) || r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" ||
		len(r.Header.Values(pilotCompactStateHeader)) != 1 || r.Header.Get(pilotCompactStateHeader) != pilotCompactStateProfile ||
		len(r.Header.Values(cacheConsentHeader)) != 1 || r.Header.Get(cacheConsentHeader) != cacheConsentV2 {
		return nil, bad
	}
	var q steadyNames
	if strictJSON(body, &q) != nil || !q.MaterialsUnchanged || q.Mode != "direct" || req.KnownAttempt != q.Attempt || req.Revision != q.Revision ||
		req.Peer != q.Peer || req.Scope != q.Scope || req.Epoch != q.Epoch {
		return nil, bad
	}
	canonical, err := json.Marshal(q)
	if err != nil || !bytes.Equal(bytes.TrimSpace(body), canonical) {
		return nil, bad
	}
	expanded, err := json.Marshal(pilotReply{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, Revision: q.Revision, Mode: q.Mode, ValidForMS: q.ValidForMS, MaterialsUnchanged: q.MaterialsUnchanged, Attempt: q.Attempt, Receipt: q.Receipt, MediaBits: q.MediaBits, PairWire: q.PairWire, Chosen6: q.Chosen6})
	if err != nil || len(expanded) > 4096 {
		return nil, bad
	}
	return expanded, nil
}

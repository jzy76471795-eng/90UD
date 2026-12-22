package main

import "net/http"

func (q steadyNames) expandSignal() directSignalReply {
	return directSignalReply{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, Revision: q.Revision, Mode: q.Mode, ValidForMS: q.ValidForMS, MaterialsUnchanged: q.MaterialsUnchanged, Attempt: q.Attempt, Receipt: q.Receipt, MediaBits: q.MediaBits, PairWire: q.PairWire, Chosen6: q.Chosen6}
}
func (q directSignalReply) shortenSignal(req directSignalRequest) (steadyNames, bool) {
	if req.TrialOf != 0 || req.RoomPhase != 0 || (req.Action != "probe" && req.Action != "consent") || req.KnownAttempt == "" || req.Revision == 0 ||
		!q.MaterialsUnchanged || q.Mode != "direct" || q.Attempt != req.KnownAttempt || req.Revision != q.Revision ||
		q.Peer != req.Peer || q.Scope != req.Scope || q.Epoch != req.Epoch {
		return steadyNames{}, false
	}
	r := steadyNames{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, Revision: q.Revision, Mode: q.Mode, ValidForMS: q.ValidForMS, MaterialsUnchanged: q.MaterialsUnchanged, Attempt: q.Attempt, Receipt: q.Receipt, MediaBits: q.MediaBits, PairWire: q.PairWire, Chosen6: q.Chosen6}
	// A new field, a mixed profile or any non-steady data forces the full reply.
	return r, r.expandSignal() == q
}
func writeSteadyReply(w http.ResponseWriter, r *http.Request, req directSignalRequest, q directSignalReply) bool {
	if !*signalNames || !signalNameAgreed(r.Header) || r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" {
		return false
	}
	compact, ok := q.shortenSignal(req)
	if !ok {
		return false
	}
	w.Header().Set(signalNameHeader, signalNameProfile)
	response(w, http.StatusOK, compact)
	return true
}

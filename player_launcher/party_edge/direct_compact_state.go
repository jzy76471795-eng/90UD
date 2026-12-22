package main

// A compact reply is usable only after the installed pair already holds its
// authenticated key. Reusing it never transfers credentials to another attempt.
func samePilotActiveState(active, reply pilotReply, request pilotRequest) bool {
	if !reply.MaterialsUnchanged {
		return samePilotSecrets(active, reply)
	}
	if (active.LAN == nil) != (reply.LAN == nil) || active.LAN != nil && *active.LAN != *reply.LAN {
		return false
	}
	return active.Key != "" && (request.Action == "probe" || request.Action == "consent" && len(request.Receipt) == 32) && request.KnownAttempt != "" &&
		request.KnownAttempt == active.Attempt && reply.Attempt == active.Attempt &&
		request.Revision != 0 && request.Revision == active.Revision && reply.Revision == active.Revision &&
		reply.Mode == "direct" && reply.ICE == nil && reply.Key == ""
}

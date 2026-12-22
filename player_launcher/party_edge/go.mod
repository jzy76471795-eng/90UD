module partyrelay

go 1.26.10

require (
	90us.local/direct-party-payload v0.0.0
	github.com/gorilla/websocket v1.5.3
	partyice v0.0.0
)

require (
	90us.local/direct-party-wss v0.0.0
	github.com/google/uuid v1.6.0 // indirect
	github.com/pion/dtls/v3 v3.1.9 // indirect
	github.com/pion/ice/v4 v4.4.10 // indirect
	github.com/pion/logging v0.2.4 // indirect
	github.com/pion/mdns/v2 v2.2.2 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/stun/v4 v4.0.1 // indirect
	github.com/pion/transport/v5 v5.0.1 // indirect
	github.com/pion/turn/v5 v5.1.2 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/crypto v0.48.0 // indirect
	golang.org/x/net v0.49.0 // indirect
	golang.org/x/sys v0.41.0 // indirect
	golang.org/x/time v0.14.0 // indirect
)

replace partyice => ./ice

replace 90us.local/direct-party-payload => ./peerpayload

replace 90us.local/direct-party-wss => ./peerwss

require 90us.local/ordered-reliable v0.0.0
replace 90us.local/ordered-reliable => ./ordered

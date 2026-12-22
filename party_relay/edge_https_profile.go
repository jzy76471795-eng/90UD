package main

import "net/http"

const edgeHTTPSProfileHeader = "X-Relay-Edge-HTTPS"
const edgeHTTPSHTTP2Profile = "h2-v1"

func edgeHTTPSProtocols(allowHTTP2 bool) *http.Protocols {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(allowHTTP2)
	return protocols
}

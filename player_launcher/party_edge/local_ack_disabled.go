//go:build !windows || !localackdiag

package main

// No opt-in JSON fields are permitted on an ordinary edge.
type localACKExchangeFields struct{}
type localACKController struct{}

func (*localACKController) arm(*edgeClient, string, localACKExchangeFields) localACKExchangeFields {
	return localACKExchangeFields{}
}
func (*localACKController) stop() {}

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStandalonePartyStreamNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		enabled, h2 bool
		offers      int
		accepted    bool
	}{
		{"enabled", true, true, 1, true}, {"disabled", false, true, 1, false},
		{"no_offer", true, true, 0, false}, {"ambiguous", true, true, 2, false}, {"h1_only", true, false, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{2: true})
			h.s.standaloneStream = tc.enabled
			h.s.partyStateStream = true
			grant := h.grant(1)
			h.bind(grant, 1, 101, 11, 1)
			headers := http.Header{}
			headers.Set("Authorization", "Bearer "+grant.Token)
			if tc.h2 {
				headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
			}
			headers.Set(directSignalHeader, directSignalProfile)
			headers.Set(independentControlHeader, independentControlProfile)
			headers.Set(managedRelayWireHeader, managedRelayWireProfile)
			headers.Set(edgeStateStreamHeader, edgeStateStreamProfile)
			headers.Set(partyStreamHeader, partyStreamProfile)
			for range tc.offers {
				headers.Add(standaloneStreamHeader, partyStreamProfile)
			}
			endpoint := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
			c, reply, err := h.dial.Dial(endpoint, headers)
			if err != nil {
				t.Fatal("H1 upgrade failed")
			}
			defer c.Close()
			if (reply.Header.Get(standaloneStreamHeader) == partyStreamProfile) != tc.accepted {
				t.Fatal("unexpected standalone profile")
			}
			for _, name := range []string{directSignalHeader, independentControlHeader, managedRelayWireHeader, edgeStateStreamHeader, partyStreamHeader} {
				if reply.Header.Get(name) != "" {
					t.Fatal("unrelated capability enabled")
				}
			}
			s := h.s.registry.lookup(grant.Member)
			await(t, func() bool { return s.connected.Load() })
			if s.stateStreamEnabled.Load() != tc.accepted || s.directSource.IsValid() || s.httpsLease.active(time.Now()) {
				t.Fatal("standalone negotiation changed authorization")
			}
			check := func(client *http.Client, profile string, want int) {
				req := directSignedRequest(t, h.http.URL, edgeStateStreamPath, grant, nil)
				req.Header.Set(edgeStateStreamHeader, profile)
				res, err := client.Do(req)
				if err != nil {
					t.Fatal("state stream request failed")
				}
				defer res.Body.Close()
				if res.StatusCode != want {
					t.Fatalf("status %d, want %d", res.StatusCode, want)
				}
				if want == http.StatusOK {
					replay, err := client.Do(req.Clone(req.Context()))
					if err != nil {
						t.Fatal("single-use check failed")
					}
					defer replay.Body.Close()
					if replay.StatusCode != http.StatusUnauthorized {
						t.Fatal("same signed request accepted twice")
					}
				}
			}
			check(h.client, partyStreamProfile, http.StatusBadRequest)
			if tc.accepted {
				check(h2, edgeStateStreamProfile, http.StatusBadRequest)
				check(h2, partyStreamProfile, http.StatusOK)
			} else if tc.h2 {
				check(h2, partyStreamProfile, http.StatusBadRequest)
			} else {
				check(h2, partyStreamProfile, http.StatusMisdirectedRequest)
			}
		})
	}
}

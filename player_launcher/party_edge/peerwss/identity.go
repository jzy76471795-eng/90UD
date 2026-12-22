package partywss

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"time"
)

// Pin is the SHA-256 digest of the exact leaf DER certificate.
type Pin [32]byte

// NewIdentity produces an ephemeral certificate usable on either side.
// The authenticated control plane exchanges the pin, never the private key.
func NewIdentity() (tls.Certificate, Pin, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, Pin{}, err
	}
	sn, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, Pin{}, err
	}
	sn.SetBit(sn, 127, 1)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: sn, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	leaf, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, Pin{}, err
	}
	return tls.Certificate{Certificate: [][]byte{leaf}, PrivateKey: key}, sha256.Sum256(leaf), nil
}

func pinnedTLS(cfg Config, server bool) *tls.Config {
	verify := func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return ErrPin
		}
		leaf := state.PeerCertificates[0]
		presented := sha256.Sum256(leaf.Raw)
		now := time.Now()
		if subtle.ConstantTimeCompare(presented[:], cfg.PeerPin[:]) != 1 ||
			now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
			return ErrPin
		}
		return nil
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cfg.Identity},
		VerifyConnection: verify, SessionTicketsDisabled: true, NextProtos: []string{"http/1.1"},
	}
	if server {
		tlsCfg.ClientAuth = tls.RequireAnyClientCert
	} else {
		// This connection uses only the mandatory exact pin above as its trust
		// anchor. It never falls back to ambient CAs or to an unverified peer.
		tlsCfg.InsecureSkipVerify = true
	}
	return tlsCfg
}

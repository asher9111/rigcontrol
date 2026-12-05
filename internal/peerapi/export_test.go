package peerapi

import (
	"crypto/x509"
	"time"

	"rigcontrol/internal/peers"
	"rigcontrol/internal/trust"
)

// AcceptPairEvent exposes the joiner's check of an "allowed" event.
func AcceptPairEvent(st *trust.State, memberCert, caCert, hostCert []byte, rl trust.RevocationList, tlsHost *x509.Certificate, addr, hostFP string) (peers.Peer, error) {
	return acceptPairEvent(st, pairEvent{MemberCert: memberCert, CACert: caCert, HostCert: hostCert, Revocations: &rl}, tlsHost, addr, hostFP)
}

// SetCodeWait changes how long a joiner waits for the host's code after
// revealing its nonce and returns a restore function.
func SetCodeWait(d time.Duration) (restore func()) {
	old := codeWait
	codeWait = d
	return func() { codeWait = old }
}

// SetAfterOpenHook installs the test hook and returns a restore function.
func SetAfterOpenHook(f func(path string)) (restore func()) {
	old := afterOpenHook
	afterOpenHook = f
	return func() { afterOpenHook = old }
}

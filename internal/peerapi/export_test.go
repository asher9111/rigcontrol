package peerapi

import (
	"crypto/x509"

	"rigcontrol/internal/peers"
	"rigcontrol/internal/trust"
)

// AcceptPairEvent exposes the joiner's check of an "allowed" event.
func AcceptPairEvent(st *trust.State, memberCert, caCert, hostCert []byte, rl trust.RevocationList, tlsHost *x509.Certificate, addr, hostFP string) (peers.Peer, error) {
	return acceptPairEvent(st, pairEvent{MemberCert: memberCert, CACert: caCert, HostCert: hostCert, Revocations: &rl}, tlsHost, addr, hostFP)
}

// SetAfterOpenHook installs the test hook and returns a restore function.
func SetAfterOpenHook(f func(path string)) (restore func()) {
	old := afterOpenHook
	afterOpenHook = f
	return func() { afterOpenHook = old }
}

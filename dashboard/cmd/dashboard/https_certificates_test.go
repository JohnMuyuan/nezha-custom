package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHTTPSCertificateReload(t *testing.T) {
	certPath, keyPath := writeTestCertificate(t, t.TempDir())
	initial, err := tls.LoadX509KeyPair(certPath, keyPath)
	require.NoError(t, err)
	certificates := &dashboardCertificates{}
	certificates.active.Store(&initial)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := &http.Server{TLSConfig: &tls.Config{GetCertificate: certificates.get}}
	served := make(chan error, 1)
	go func() { served <- serveDashboardHTTPS(server, listener) }()
	defer func() { require.NoError(t, server.Close()); require.ErrorIs(t, <-served, http.ErrServerClosed) }()
	check := func(expected *tls.Certificate) {
		t.Helper()
		// No SNI: the callback must still run when connecting to an IP.
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		require.NoError(t, err)
		defer conn.Close()
		require.Equal(t, expected.Certificate[0], conn.ConnectionState().PeerCertificates[0].Raw)
	}
	check(&initial)
	require.NoError(t, certificates.reload(certPath, keyPath, time.Now()))
	require.Same(t, &initial, certificates.active.Load())
	nextCert, nextKey := writeTestCertificate(t, t.TempDir())
	renewed, err := tls.LoadX509KeyPair(nextCert, nextKey)
	require.NoError(t, err)
	require.NoError(t, os.Remove(certPath))
	require.Error(t, certificates.reload(certPath, keyPath, time.Now()))
	require.NoError(t, os.WriteFile(certPath, []byte("incomplete"), 0600))
	require.Error(t, certificates.reload(certPath, keyPath, time.Now()))
	require.Error(t, certificates.reload(nextCert, keyPath, time.Now()))
	require.Error(t, certificates.reload(nextCert, nextKey, time.Now().Add(2*time.Hour)))
	require.Error(t, certificates.reload(nextCert, nextKey, time.Now().Add(-2*time.Hour)))
	check(&initial)
	require.NoError(t, os.Remove(certPath))
	require.NoError(t, os.Symlink(nextCert, certPath))
	require.NoError(t, os.Remove(keyPath))
	require.NoError(t, os.Symlink(nextKey, keyPath))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); certificates.watch(ctx, certPath, keyPath, time.Millisecond) }()
	require.Eventually(t, func() bool { current, _ := certificates.get(nil); return current != &initial }, 3*time.Second, time.Millisecond)
	check(&renewed)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watcher did not stop")
	}
}

func writeTestCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600))
	return certPath, keyPath
}

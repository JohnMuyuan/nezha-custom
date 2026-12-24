package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nezhahq/agent/model"
)

// A relay's self-signed certificate is vouched for by nobody, so agents connect
// with insecure_tls. Only the pin keeps others on the path from reading the
// client secret and issuing commands.
func TestCertPinRejectsImpostorRelay(t *testing.T) {
	dir := t.TempDir()
	cert, err := loadOrCreateRelayCert(dir, ":0")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cert.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.TrimSpace(string(raw))
	if err := os.Remove(filepath.Join(dir, "cert.sha256")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateRelayCert(dir, ":0"); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, "cert.sha256")); strings.TrimSpace(string(again)) != pin {
		t.Fatalf("restart published pin %q, want %q", again, pin)
	}
	impostor, err := loadOrCreateRelayCert(t.TempDir(), ":0")
	if err != nil {
		t.Fatal(err)
	}

	dial := func(serverCert tls.Certificate, pin string) error {
		listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{serverCert}})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			if conn, err := listener.Accept(); err == nil {
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
			}
		}()
		client, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return tls.Client(client, &tls.Config{InsecureSkipVerify: true, VerifyConnection: verifyCertPin(pin)}).HandshakeContext(ctx)
	}
	if err := dial(cert, " "+strings.ToUpper(pin)); err != nil {
		t.Fatalf("pinned relay refused: %v", err)
	}
	if err := dial(impostor, pin); err == nil || !strings.Contains(err.Error(), "cert_pin") {
		t.Fatalf("impostor accepted: %v", err)
	}
	if err := dial(cert, "not-a-pin"); err == nil {
		t.Fatal("a malformed pin must not disable the check")
	}
}

func TestFailoverCandidatesCarryTheirPins(t *testing.T) {
	cfg := &model.AgentConfig{
		FallbackServer: "a:1", FallbackTLS: true, FallbackCertPin: "pin-a",
		FallbackServers: []model.FallbackEndpoint{{Server: "b:1", TLS: true, CertPin: "pin-b"}, {Server: "c:1", Standby: true, CertPin: "pin-c"}},
	}
	primary := connectionConfigTuple{Server: "p:1", CertPin: "pin-p", snapshot: cfg}
	want := map[string]string{"p:1": "pin-p", "a:1": "pin-a", "b:1": "pin-b", "c:1": "pin-c"}
	candidates := buildFailoverCandidates(primary, cfg)
	if len(candidates) != len(want) {
		t.Fatalf("got %d candidates", len(candidates))
	}
	for _, c := range candidates {
		if c.Tuple.CertPin != want[c.Tuple.Server] {
			t.Errorf("%s has pin %q", c.Tuple.Server, c.Tuple.CertPin)
		}
		// The run loop drops a connection whose snapshot is not the live config:
		// a backup without it could never be used.
		if c.Tuple.snapshot != cfg {
			t.Errorf("%s lost its configuration snapshot", c.Tuple.Server)
		}
	}
}

func TestRelaySlotsAreBoundedPerSource(t *testing.T) {
	tracker := newRelayConnTracker()
	for range defaultRelayMaxConnsPerIP {
		if !tracker.acquireIP("198.51.100.1") {
			t.Fatal("refused below the limit")
		}
	}
	if tracker.acquireIP("198.51.100.1") {
		t.Fatal("one source may hold every slot")
	}
	if !tracker.acquireIP("198.51.100.2") {
		t.Fatal("another source was refused")
	}
	tracker.releaseIP("198.51.100.1")
	if !tracker.acquireIP("198.51.100.1") {
		t.Fatal("a released slot was not reusable")
	}
	for addr, want := range map[string]string{
		"198.51.100.1:9": "198.51.100.1", "[::ffff:198.51.100.1]:9": "198.51.100.1", "[2001:db8:1:2::9]:9": "2001:db8:1:2::/64",
	} {
		tcp, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := relaySourceIP(tcp); got != want {
			t.Errorf("relaySourceIP(%s) = %s, want %s", addr, got, want)
		}
	}
}

// A peer that connects to a TLS relay and stays silent must not cost an upstream
// connection.
func TestTLSRelayDialsUpstreamOnlyAfterHandshake(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	reached := make(chan struct{}, 2)
	go func() {
		for {
			conn, err := upstream.Accept()
			if err != nil {
				return
			}
			reached <- struct{}{}
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan string, 1)
	go func() {
		_ = runRelay(ctx, relayConfig{Listen: "127.0.0.1:0", Upstream: upstream.Addr().String(), Mode: relayModeTLS, CertDir: t.TempDir(),
			OnReady: func(addr, _ string) { ready <- addr }})
	}()
	addr := <-ready
	silent, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	select {
	case <-reached:
		t.Fatal("upstream dialled for a silent peer")
	case <-time.After(300 * time.Millisecond):
	}
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not reached after the handshake")
	}
}

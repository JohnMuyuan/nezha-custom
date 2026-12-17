package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nezhahq/agent/model"
)

func TestFallbackConnectionTuple(t *testing.T) {
	cfg := &model.AgentConfig{
		Server:              "relay.example:20070",
		ClientSecret:        "secret-1",
		UUID:                "00000000-0000-0000-0000-000000000037",
		TLS:                 true,
		InsecureTLS:         true,
		FallbackServer:      "nzzz.yp.fyi:20070",
		FallbackTLS:         false,
		FallbackInsecureTLS: false,
	}
	base := connectionConfigTuple{Server: cfg.Server, TLS: cfg.TLS, InsecureTLS: cfg.InsecureTLS}
	fb, ok := base.withFallback(cfg)
	if !ok || fb.Server != "nzzz.yp.fyi:20070" || fb.TLS || fb.InsecureTLS {
		t.Fatalf("unexpected fallback tuple: ok=%v fb=%+v", ok, fb)
	}
	if _, ok := base.withFallback(&model.AgentConfig{Server: cfg.Server, FallbackServer: cfg.Server}); ok {
		t.Fatal("same fallback server should be ignored")
	}
	setActiveServerOverride("")
	if got := activeServerAddress(cfg); got != cfg.Server {
		t.Fatalf("activeServerAddress = %q, want %q", got, cfg.Server)
	}
	setActiveServerOverride(fb.Server)
	t.Cleanup(func() { setActiveServerOverride("") })
	if got := activeServerAddress(cfg); got != fb.Server {
		t.Fatalf("activeServerAddress override = %q, want %q", got, fb.Server)
	}
}

func TestRelayTCPAndUDPForwarding(t *testing.T) {
	upTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upTCP.Close()
	go func() {
		for {
			c, err := upTCP.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// Match UDP upstream on the same port as TCP (or fall back to separate port by testing TCP+UDP on matching port).
	tcpPort := upTCP.Addr().(*net.TCPAddr).Port
	upUDP, err := net.ListenPacket("udp", (&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: tcpPort}).String())
	if err != nil {
		t.Skipf("could not bind matching UDP port %d: %v", tcpPort, err)
	}
	defer upUDP.Close()
	go func() {
		buf := make([]byte, 1024)
		for {
			n, addr, err := upUDP.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = upUDP.WriteTo(buf[:n], addr)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type addrs struct{ tcp, udp string }
	readyCh := make(chan addrs, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runRelay(ctx, relayConfig{
			Listen:   "127.0.0.1:0",
			Upstream: upTCP.Addr().String(),
			Mode:     relayModeTCPUDP,
			OnReady: func(tcpAddr, udpAddr string) {
				readyCh <- addrs{tcp: tcpAddr, udp: udpAddr}
			},
		})
	}()

	var got addrs
	select {
	case got = <-readyCh:
	case err := <-errCh:
		t.Fatalf("relay exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relay ready")
	}

	// TCP echo
	tc, err := net.DialTimeout("tcp", got.tcp, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	_ = tc.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := tc.Write([]byte("hello-relay-tcp")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := tc.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "hello-relay-tcp" {
		t.Fatalf("tcp echo = %q", string(buf[:n]))
	}

	// UDP echo
	uc, err := net.DialTimeout("udp", got.udp, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	_ = uc.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := uc.Write([]byte("hello-relay-udp")); err != nil {
		t.Fatal(err)
	}
	n, err = uc.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "hello-relay-udp" {
		t.Fatalf("udp echo = %q", string(buf[:n]))
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("relay returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relay shutdown")
	}
}

func TestRelayTLSTerminationAndCertReuse(t *testing.T) {
	upTCP, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upTCP.Close()
	go func() {
		for {
			c, err := upTCP.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	certDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runRelay(ctx, relayConfig{
			Listen:   "127.0.0.1:0",
			Upstream: upTCP.Addr().String(),
			Mode:     relayModeTLS,
			CertDir:  certDir,
			OnReady: func(tcpAddr, udpAddr string) {
				if udpAddr != "" {
					t.Errorf("expected no UDP listener in tls mode, got %q", udpAddr)
				}
				readyCh <- tcpAddr
			},
		})
	}()

	var listenAddr string
	select {
	case listenAddr = <-readyCh:
	case err := <-errCh:
		t.Fatalf("tls relay exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tls relay ready")
	}

	conn, err := tls.Dial("tcp", listenAddr, &tls.Config{
		InsecureSkipVerify: true, // #nosec G402 -- self-signed cert unit test
		NextProtos:         []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if proto := conn.ConnectionState().NegotiatedProtocol; proto != "h2" {
		t.Fatalf("negotiated ALPN = %q, want h2", proto)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("hello-tls-h2")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "hello-tls-h2" {
		t.Fatalf("tls echo = %q", string(buf[:n]))
	}

	firstCert, err := os.ReadFile(filepath.Join(certDir, "cert.pem"))
	if err != nil || len(firstCert) == 0 {
		t.Fatalf("expected cert.pem written: %v", err)
	}
	if _, err := loadOrCreateRelayCert(certDir, "127.0.0.1:0"); err != nil {
		t.Fatalf("reuse cert failed: %v", err)
	}
	secondCert, err := os.ReadFile(filepath.Join(certDir, "cert.pem"))
	if err != nil || string(firstCert) != string(secondCert) {
		t.Fatal("expected existing cert.pem to be reused")
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("tls relay shutdown error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tls relay shutdown")
	}
}

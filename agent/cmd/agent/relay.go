package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	relayModeTCPUDP           = "tcp+udp"
	relayModeTLS              = "tls"
	defaultRelayCertDir       = "/opt/nezha/relay"
	defaultRelayMaxConns      = 128
	defaultRelayMaxConnsPerIP = 32
	relayHandshakeTimeout     = 10 * time.Second
	defaultRelayMaxUDPSess    = 256
	defaultRelayUDPIdle       = 3 * time.Minute
	defaultRelayDialTimeout   = 10 * time.Second
	defaultRelayResolveTTL    = 5 * time.Minute
	defaultRelayKeepAlive     = 30 * time.Second
	defaultRelayUDPBufferSize = 4096
)

type relayConfig struct {
	Listen      string
	Upstream    string
	Mode        string
	CertDir     string
	MaxConns    int
	MaxUDPSess  int
	UDPIdle     time.Duration
	DialTimeout time.Duration
	OnReady     func(tcpAddr, udpAddr string)
}

func runRelayCommand(cfg relayConfig) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runRelay(ctx, cfg)
}

func runRelay(ctx context.Context, cfg relayConfig) error {
	cfg.Listen = strings.TrimSpace(cfg.Listen)
	cfg.Upstream = strings.TrimSpace(cfg.Upstream)
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = relayModeTCPUDP
	}
	if cfg.Listen == "" || cfg.Upstream == "" {
		return errors.New("relay requires both --listen and --upstream")
	}
	if cfg.Mode != relayModeTCPUDP && cfg.Mode != relayModeTLS {
		return fmt.Errorf("unsupported relay mode %q (want %q or %q)", cfg.Mode, relayModeTCPUDP, relayModeTLS)
	}
	if cfg.CertDir == "" {
		cfg.CertDir = defaultRelayCertDir
	}
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = defaultRelayMaxConns
	}
	if cfg.MaxUDPSess <= 0 {
		cfg.MaxUDPSess = defaultRelayMaxUDPSess
	}
	if cfg.UDPIdle <= 0 {
		cfg.UDPIdle = defaultRelayUDPIdle
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = defaultRelayDialTimeout
	}

	var tlsCfg *tls.Config
	if cfg.Mode == relayModeTLS {
		cert, err := loadOrCreateRelayCert(cfg.CertDir, cfg.Listen)
		if err != nil {
			return fmt.Errorf("prepare relay TLS certificate: %w", err)
		}
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"h2"},
		}
	}

	rawTCP, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen tcp %s: %w", cfg.Listen, err)
	}
	var tcpLn net.Listener = rawTCP
	if tlsCfg != nil {
		tcpLn = tls.NewListener(rawTCP, tlsCfg)
	}

	var udpConn net.PacketConn
	udpAddrStr := ""
	if cfg.Mode == relayModeTCPUDP {
		udpConn, err = net.ListenPacket("udp", cfg.Listen)
		if err != nil {
			_ = tcpLn.Close()
			return fmt.Errorf("listen udp %s: %w", cfg.Listen, err)
		}
		udpAddrStr = udpConn.LocalAddr().String()
	}

	log.Printf("NEZHA-RELAY>> listening on %s (mode=%s) -> upstream %s", tcpLn.Addr().String(), cfg.Mode, cfg.Upstream)
	if cfg.OnReady != nil {
		cfg.OnReady(tcpLn.Addr().String(), udpAddrStr)
	}

	var wg sync.WaitGroup
	activeConns := newRelayConnTracker()

	go func() {
		<-ctx.Done()
		_ = tcpLn.Close()
		if udpConn != nil {
			_ = udpConn.Close()
		}
		activeConns.closeAll()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		serveRelayTCP(ctx, tcpLn, cfg, activeConns)
	}()

	if udpConn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveRelayUDP(ctx, udpConn, cfg)
		}()
	}

	wg.Wait()
	log.Printf("NEZHA-RELAY>> stopped")
	return nil
}

type relayConnTracker struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
	perIP map[string]int
}

// acquireIP bounds the slots of one source: the port is public, and without a
// bound a single stranger could hold every slot and cut off all agents.
func (t *relayConnTracker) acquireIP(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.perIP[ip] >= defaultRelayMaxConnsPerIP {
		return false
	}
	t.perIP[ip]++
	return true
}

func (t *relayConnTracker) releaseIP(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.perIP[ip]--; t.perIP[ip] <= 0 {
		delete(t.perIP, ip)
	}
}

// relaySourceIP groups an IPv6 /64, which one user normally holds entirely.
func relaySourceIP(addr net.Addr) string {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return addr.String()
	}
	ip := ap.Addr().Unmap().WithZone("")
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

func newRelayConnTracker() *relayConnTracker {
	return &relayConnTracker{conns: make(map[net.Conn]struct{}), perIP: make(map[string]int)}
}

func (t *relayConnTracker) add(c net.Conn) {
	t.mu.Lock()
	t.conns[c] = struct{}{}
	t.mu.Unlock()
}

func (t *relayConnTracker) remove(c net.Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	t.mu.Unlock()
}

func (t *relayConnTracker) closeAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for c := range t.conns {
		_ = c.Close()
	}
}

func enableTCPKeepAlive(c net.Conn) {
	type keepAliver interface {
		SetKeepAlive(bool) error
		SetKeepAlivePeriod(time.Duration) error
	}
	if ka, ok := c.(keepAliver); ok {
		_ = ka.SetKeepAlive(true)
		_ = ka.SetKeepAlivePeriod(defaultRelayKeepAlive)
	}
}

func closeWrite(c net.Conn) {
	type closeWriter interface {
		CloseWrite() error
	}
	if cw, ok := c.(closeWriter); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

func serveRelayTCP(ctx context.Context, ln net.Listener, cfg relayConfig, tracker *relayConnTracker) {
	sem := make(chan struct{}, cfg.MaxConns)
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		clientConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			log.Printf("NEZHA-RELAY>> tcp accept error: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		source := relaySourceIP(clientConn.RemoteAddr())
		if !tracker.acquireIP(source) {
			_ = clientConn.Close()
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			tracker.releaseIP(source)
			log.Printf("NEZHA-RELAY>> tcp max connections (%d) reached, dropping %s", cfg.MaxConns, clientConn.RemoteAddr())
			_ = clientConn.Close()
			continue
		}
		wg.Add(1)
		go func(src net.Conn) {
			defer wg.Done()
			defer func() { <-sem }()
			defer tracker.releaseIP(source)
			pipeRelayTCP(ctx, src, cfg.Upstream, cfg.DialTimeout, tracker)
		}(clientConn)
	}
}

func pipeRelayTCP(ctx context.Context, src net.Conn, upstream string, dialTimeout time.Duration, tracker *relayConnTracker) {
	tracker.add(src)
	defer func() {
		tracker.remove(src)
		_ = src.Close()
	}()
	if tlsConn, ok := src.(*tls.Conn); ok {
		// Accept does not handshake. Do it here with a deadline, before spending
		// an upstream connection on a peer that never speaks TLS.
		handshakeCtx, cancel := context.WithTimeout(ctx, relayHandshakeTimeout)
		err := tlsConn.HandshakeContext(handshakeCtx)
		cancel()
		if err != nil {
			return
		}
		enableTCPKeepAlive(tlsConn.NetConn())
	} else {
		enableTCPKeepAlive(src)
	}

	dialer := net.Dialer{Timeout: dialTimeout, KeepAlive: defaultRelayKeepAlive}
	dst, err := dialer.DialContext(ctx, "tcp", upstream)
	if err != nil {
		log.Printf("NEZHA-RELAY>> dial upstream %s failed: %v", upstream, err)
		return
	}
	tracker.add(dst)
	defer func() {
		tracker.remove(dst)
		_ = dst.Close()
	}()

	done := make(chan struct{}, 2)
	copyDir := func(w, r net.Conn) {
		_, _ = io.Copy(w, r)
		closeWrite(w)
		done <- struct{}{}
	}
	go copyDir(dst, src)
	go copyDir(src, dst)

	<-done
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
	}
}

type relayUDPSession struct {
	upstream *net.UDPConn
	client   net.Addr
	lastSeen time.Time
}

func serveRelayUDP(ctx context.Context, pc net.PacketConn, cfg relayConfig) {
	var (
		mu             sync.Mutex
		sessions       = make(map[string]*relayUDPSession)
		resolvedAddr   *net.UDPAddr
		resolvedAt     time.Time
		sessionsWg     sync.WaitGroup
		cleanupTicker  = time.NewTicker(30 * time.Second)
	)
	defer cleanupTicker.Stop()

	resolveUpstream := func(now time.Time) (*net.UDPAddr, error) {
		mu.Lock()
		cached := resolvedAddr
		fresh := cached != nil && now.Sub(resolvedAt) < defaultRelayResolveTTL
		mu.Unlock()
		if fresh {
			return cached, nil
		}
		addr, err := net.ResolveUDPAddr("udp", cfg.Upstream)
		if err != nil {
			if cached != nil {
				return cached, nil
			}
			return nil, err
		}
		mu.Lock()
		resolvedAddr = addr
		resolvedAt = now
		mu.Unlock()
		return addr, nil
	}

	closeAllSessions := func() {
		mu.Lock()
		for k, s := range sessions {
			_ = s.upstream.Close()
			delete(sessions, k)
		}
		mu.Unlock()
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				closeAllSessions()
				return
			case now := <-cleanupTicker.C:
				cutoff := now.Add(-cfg.UDPIdle)
				mu.Lock()
				for k, s := range sessions {
					if s.lastSeen.Before(cutoff) {
						_ = s.upstream.Close()
						delete(sessions, k)
					}
				}
				mu.Unlock()
			}
		}
	}()

	getSession := func(client net.Addr, now time.Time) (*relayUDPSession, error) {
		key := client.String()
		mu.Lock()
		if s, ok := sessions[key]; ok {
			s.lastSeen = now
			mu.Unlock()
			return s, nil
		}
		mu.Unlock()

		upAddr, err := resolveUpstream(now)
		if err != nil {
			return nil, err
		}
		upConn, err := net.DialUDP("udp", nil, upAddr)
		if err != nil {
			return nil, err
		}

		sess := &relayUDPSession{upstream: upConn, client: client, lastSeen: now}
		mu.Lock()
		if existing, ok := sessions[key]; ok {
			existing.lastSeen = now
			mu.Unlock()
			_ = upConn.Close()
			return existing, nil
		}
		if len(sessions) >= cfg.MaxUDPSess {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, s := range sessions {
				if first || s.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = s.lastSeen
					first = false
				}
			}
			if oldest, ok := sessions[oldestKey]; ok {
				_ = oldest.upstream.Close()
				delete(sessions, oldestKey)
			}
		}
		sessions[key] = sess
		mu.Unlock()

		sessionsWg.Add(1)
		go func(k string, s *relayUDPSession) {
			defer sessionsWg.Done()
			buf := make([]byte, defaultRelayUDPBufferSize)
			for {
				n, err := s.upstream.Read(buf)
				if err != nil {
					mu.Lock()
					if cur, ok := sessions[k]; ok && cur == s {
						delete(sessions, k)
					}
					mu.Unlock()
					_ = s.upstream.Close()
					return
				}
				mu.Lock()
				s.lastSeen = time.Now()
				mu.Unlock()
				_, _ = pc.WriteTo(buf[:n], s.client)
			}
		}(key, sess)

		return sess, nil
	}

	buf := make([]byte, defaultRelayUDPBufferSize)
	for {
		n, clientAddr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			log.Printf("NEZHA-RELAY>> udp read error: %v", err)
			continue
		}
		sess, err := getSession(clientAddr, time.Now())
		if err != nil {
			log.Printf("NEZHA-RELAY>> udp upstream session error: %v", err)
			continue
		}
		_ = sess.upstream.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := sess.upstream.Write(buf[:n]); err != nil {
			_ = sess.upstream.Close()
			mu.Lock()
			if cur, ok := sessions[clientAddr.String()]; ok && cur == sess {
				delete(sessions, clientAddr.String())
			}
			mu.Unlock()
		}
	}
	closeAllSessions()
	sessionsWg.Wait()
}

func loadOrCreateRelayCert(certDir, listenAddr string) (tls.Certificate, error) {
	if err := os.MkdirAll(certDir, 0700); err != nil {
		return tls.Certificate{}, err
	}
	certPath := filepath.Join(certDir, "cert.pem")
	keyPath := filepath.Join(certDir, "key.pem")
	if cert, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		return cert, writeRelayCertPin(certDir, cert)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now().Add(-1 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "nezha-relay"},
		NotBefore:             now,
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"nezha-relay", "localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	if host, _, splitErr := net.SplitHostPort(listenAddr); splitErr == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		return tls.Certificate{}, err
	}
	_ = os.Chmod(keyPath, 0600)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, err
	}
	return cert, writeRelayCertPin(certDir, cert)
}

// writeRelayCertPin publishes the fingerprint the dashboard hands to agents.
func writeRelayCertPin(certDir string, cert tls.Certificate) error {
	sum := sha256.Sum256(cert.Certificate[0])
	return os.WriteFile(filepath.Join(certDir, "cert.sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0644)
}

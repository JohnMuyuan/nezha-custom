package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nezhahq/agent/model"
	"github.com/nezhahq/agent/pkg/monitor"
	pb "github.com/nezhahq/agent/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

type connectionConfigTuple struct {
	Server      string
	authority   string
	snapshot    *model.AgentConfig
	TLS         bool
	InsecureTLS bool
	CertPin     string
	Auth        *model.AuthHandler
}

func loadConnectionConfigTuple() connectionConfigTuple {
	// Load once: transport and per-RPC credentials must belong to one generation,
	// otherwise a plaintext connection could receive a newly rotated secret.
	config := loadRuntimeConfig()
	server, authority := config.Server, ""
	// The Windows Go resolver may forward localhost to configured DNS.
	// Pin the dial target only; retain localhost for TLS and HTTP/2 authority.
	endpoint := strings.TrimPrefix(strings.TrimPrefix(server, "dns:///"), "passthrough:///")
	if host, port, err := net.SplitHostPort(endpoint); err == nil && strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		server, authority = net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("localhost", port)
	}
	return connectionConfigTuple{
		snapshot: config, authority: authority,
		Server:      server,
		TLS:         config.TLS,
		InsecureTLS: config.InsecureTLS,
		CertPin:     config.CertPin,
		Auth:        model.NewAuthHandler(config.ClientSecret, config.UUID, config.TLS),
	}
}

const (
	fallbackPrimaryFailureThreshold = 2
	failoverFastRetryDelay          = 2 * time.Second
	primaryProbeInterval            = 12 * time.Second
	primaryProbeTimeout             = 6 * time.Second
	primaryProbeSuccessThreshold    = 2
)

var (
	errPrimaryRecovered = errors.New("primary dashboard recovered")

	activeServerOverride atomic.Pointer[string]
	activeServerIsTLS    atomic.Bool
)

func setActiveServerOverride(addr string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		activeServerOverride.Store(nil)
		return
	}
	activeServerOverride.Store(&addr)
}

func setActiveServerTransport(addr string, useTLS bool) {
	setActiveServerOverride(addr)
	activeServerIsTLS.Store(useTLS)
}

func activeServerTLS(cfg *model.AgentConfig) bool {
	if activeServerOverride.Load() != nil {
		return activeServerIsTLS.Load()
	}
	if cfg == nil {
		return false
	}
	return cfg.TLS
}

func activeServerAddress(cfg *model.AgentConfig) string {
	if override := activeServerOverride.Load(); override != nil && *override != "" {
		return *override
	}
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Server)
}

type failoverCandidate struct {
	Tuple     connectionConfigTuple
	IsPrimary bool
	IsStandby bool
}

// buildFailoverCandidates returns an ordered, deduplicated failover ladder:
//  1. Primary server (direct or configured primary relay)
//  2. Legacy fallback_server (if configured)
//  3. Non-standby fallback_servers (multi-relay failover pool)
//  4. Standby fallback_servers (emergency standby dashboard, tried last)
func buildFailoverCandidates(primary connectionConfigTuple, cfg *model.AgentConfig) []failoverCandidate {
	primaryAddr := strings.TrimSpace(primary.Server)
	primary.Server = primaryAddr
	out := []failoverCandidate{{Tuple: primary, IsPrimary: true}}
	if cfg == nil {
		return out
	}
	seen := map[string]struct{}{}
	if primaryAddr != "" {
		seen[strings.ToLower(primaryAddr)] = struct{}{}
	}
	addEndpoint := func(server string, useTLS, insecureTLS, standby bool, certPin string) {
		server = strings.TrimSpace(server)
		if server == "" {
			return
		}
		key := strings.ToLower(server)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, failoverCandidate{
			Tuple: connectionConfigTuple{
				snapshot:    primary.snapshot,
				Server:      server,
				TLS:         useTLS,
				InsecureTLS: insecureTLS,
				CertPin:     certPin,
				Auth:        model.NewAuthHandler(cfg.ClientSecret, cfg.UUID, useTLS),
			},
			IsPrimary: false,
			IsStandby: standby,
		})
	}

	if cfg.FallbackServer != "" {
		addEndpoint(cfg.FallbackServer, cfg.FallbackTLS, cfg.FallbackInsecureTLS, false, cfg.FallbackCertPin)
	}
	for _, ep := range cfg.FallbackServers {
		if !ep.Standby {
			addEndpoint(ep.Server, ep.TLS, ep.InsecureTLS, false, ep.CertPin)
		}
	}
	for _, ep := range cfg.FallbackServers {
		if ep.Standby {
			addEndpoint(ep.Server, ep.TLS, ep.InsecureTLS, true, ep.CertPin)
		}
	}
	return out
}

type failoverSelector struct {
	primaryServer   string
	candidateIndex  int
	primaryFailures int
}

func (f *failoverSelector) selectCandidate(candidates []failoverCandidate) failoverCandidate {
	if len(candidates) == 0 {
		return failoverCandidate{}
	}
	primaryAddr := candidates[0].Tuple.Server
	if f.primaryServer != primaryAddr {
		f.primaryServer = primaryAddr
		f.candidateIndex = 0
		f.primaryFailures = 0
	}
	if f.candidateIndex < 0 || f.candidateIndex >= len(candidates) {
		f.candidateIndex = 0
	}
	return candidates[f.candidateIndex]
}

// recordConnectFailure advances the failover ladder and returns whether the
// caller should use the short retry delay when switching to a backup endpoint.
func (f *failoverSelector) recordConnectFailure(candidates []failoverCandidate) (fastSwitch bool) {
	if len(candidates) <= 1 {
		f.candidateIndex = 0
		f.primaryFailures++
		return false
	}
	if f.candidateIndex == 0 {
		f.primaryFailures++
		if f.primaryFailures >= fallbackPrimaryFailureThreshold {
			f.candidateIndex = 1
			f.primaryFailures = 0
			return true
		}
		// Retry primary promptly when backup relays/standby exist so failover takes ~15s instead of ~40s.
		return true
	}
	f.candidateIndex++
	if f.candidateIndex >= len(candidates) {
		f.candidateIndex = 0
		f.primaryFailures = 0
		return false
	}
	return true
}

func (f *failoverSelector) recordConnected() {
	f.primaryFailures = 0
}

// recordSessionEnded handles an established session disconnecting.
// On planned primary recovery or reload it resets cleanly to primary;
// on unexpected secondary drop it tries primary first before cycling backups.
func (f *failoverSelector) recordSessionEnded(cause error, reloaded bool) {
	if reloaded || errors.Is(cause, errPrimaryRecovered) {
		f.candidateIndex = 0
		f.primaryFailures = 0
		return
	}
	if f.candidateIndex > 0 {
		f.candidateIndex = 0
		f.primaryFailures = fallbackPrimaryFailureThreshold - 1
	}
}

func probePrimaryHealth(ctx context.Context, primary connectionConfigTuple) bool {
	if strings.TrimSpace(primary.Server) == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, primaryProbeTimeout)
	defer cancel()

	probeConn, err := grpc.NewClient(primary.Server, primary.dialOptions()...)
	if err != nil {
		return false
	}
	defer probeConn.Close()

	cfg := loadRuntimeConfig()
	hostInfo := monitor.GetHost(cfg).PB()
	probeClient := pb.NewNezhaServiceClient(probeConn)
	_, err = probeClient.ReportSystemInfo2(probeCtx, hostInfo)
	return err == nil
}

// startPrimaryRecoveryProbe periodically verifies end-to-end gRPC reachability
// of the primary dashboard while connected to a fallback relay or standby node.
// It only triggers failback after consecutive successes AND once no interactive
// terminal / file-manager session is running on the fallback connection.
func startPrimaryRecoveryProbe(
	ctx context.Context,
	interval time.Duration,
	requiredSuccesses int,
	probeFn func(context.Context) bool,
	hasActiveInteractive func() bool,
	onRecovered func(),
) {
	if interval <= 0 {
		interval = primaryProbeInterval
	}
	if requiredSuccesses <= 0 {
		requiredSuccesses = primaryProbeSuccessThreshold
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	consecutiveOK := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if probeFn(ctx) {
				consecutiveOK++
				if consecutiveOK >= requiredSuccesses {
					if hasActiveInteractive != nil && hasActiveInteractive() {
						println("主面板已恢复，当前存在活跃终端/文件会话，等待会话结束后自动回切主面板")
						continue
					}
					onRecovered()
					return
				}
			} else {
				consecutiveOK = 0
			}
		}
	}
}

func (c connectionConfigTuple) withFallback(cfg *model.AgentConfig) (connectionConfigTuple, bool) {
	if cfg == nil {
		return connectionConfigTuple{}, false
	}
	fb := strings.TrimSpace(cfg.FallbackServer)
	if fb == "" || fb == strings.TrimSpace(c.Server) {
		return connectionConfigTuple{}, false
	}
	return connectionConfigTuple{
		Server:      fb,
		TLS:         cfg.FallbackTLS,
		InsecureTLS: cfg.FallbackInsecureTLS,
		CertPin:     cfg.FallbackCertPin,
		Auth:        model.NewAuthHandler(cfg.ClientSecret, cfg.UUID, cfg.FallbackTLS),
	}, true
}

// verifyCertPin accepts only the pinned leaf certificate. VerifyConnection also
// runs on resumed sessions and with InsecureSkipVerify, so nobody else on the
// path can receive the client secret or issue tasks. A malformed pin matches
// nothing.
func verifyCertPin(pin string) func(tls.ConnectionState) error {
	want := strings.ToLower(strings.TrimSpace(pin))
	return func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("server presented no certificate")
		}
		sum := sha256.Sum256(state.PeerCertificates[0].Raw)
		if got := hex.EncodeToString(sum[:]); got != want {
			return fmt.Errorf("server certificate %s does not match cert_pin", got)
		}
		return nil
	}
}

func (c connectionConfigTuple) dialOptions() []grpc.DialOption {
	var securityOption grpc.DialOption
	if c.TLS {
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
		if c.InsecureTLS {
			// InsecureSkipVerify disables TLS certificate verification.
			// This exposes the connection to man-in-the-middle attacks and
			// should only be used in trusted environments or during testing.
			if c.CertPin == "" {
				log.Println("WARNING: TLS certificate verification is disabled (insecure_tls=true). Use only in trusted environments.")
			}
			tlsConfig.InsecureSkipVerify = true // #nosec G402 -- user explicitly opted in; logged above
		}
		if c.CertPin != "" {
			tlsConfig.VerifyConnection = verifyCertPin(c.CertPin)
		}
		securityOption = grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig))
	} else {
		securityOption = grpc.WithTransportCredentials(insecure.NewCredentials())
	}
	// Bound metadata and per-stream buffering. A static stream window also
	// disables BDP growth, so give the shared connection its own larger window.
	options := []grpc.DialOption{securityOption, grpc.WithPerRPCCredentials(c.Auth),
		grpc.WithMaxHeaderListSize(64 << 10), grpc.WithStaticStreamWindowSize(256 << 10), grpc.WithStaticConnWindowSize(8 << 20),
		grpc.WithDefaultCallOptions(grpc.MaxRetryRPCBufferSize(0)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             15 * time.Second,
			PermitWithoutStream: true,
		}),
	}
	if c.authority != "" {
		options = append(options, grpc.WithAuthority(c.authority))
	}
	return options
}

package main

import (
	"crypto/tls"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nezhahq/agent/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

type connectionConfigTuple struct {
	Server      string
	TLS         bool
	InsecureTLS bool
	Auth        *model.AuthHandler
}

func loadConnectionConfigTuple() connectionConfigTuple {
	// Load once: transport and per-RPC credentials must belong to one generation,
	// otherwise a plaintext connection could receive a newly rotated secret.
	config := loadRuntimeConfig()
	return connectionConfigTuple{
		Server:      config.Server,
		TLS:         config.TLS,
		InsecureTLS: config.InsecureTLS,
		Auth:        model.NewAuthHandler(config.ClientSecret, config.UUID, config.TLS),
	}
}

const fallbackPrimaryFailureThreshold = 3

var activeServerOverride atomic.Pointer[string]

func setActiveServerOverride(addr string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		activeServerOverride.Store(nil)
		return
	}
	activeServerOverride.Store(&addr)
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
		Auth:        model.NewAuthHandler(cfg.ClientSecret, cfg.UUID, cfg.FallbackTLS),
	}, true
}

func (c connectionConfigTuple) dialOptions() []grpc.DialOption {
	var securityOption grpc.DialOption
	if c.TLS {
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
		if c.InsecureTLS {
			// InsecureSkipVerify disables TLS certificate verification.
			// This exposes the connection to man-in-the-middle attacks and
			// should only be used in trusted environments or during testing.
			log.Println("WARNING: TLS certificate verification is disabled (insecure_tls=true). Use only in trusted environments.")
			tlsConfig.InsecureSkipVerify = true // #nosec G402 -- user explicitly opted in; logged above
		}
		securityOption = grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig))
	} else {
		securityOption = grpc.WithTransportCredentials(insecure.NewCredentials())
	}
	return []grpc.DialOption{
		securityOption,
		grpc.WithPerRPCCredentials(c.Auth),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             15 * time.Second,
			PermitWithoutStream: true,
		}),
	}
}

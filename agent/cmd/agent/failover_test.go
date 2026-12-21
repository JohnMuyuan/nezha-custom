package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nezhahq/agent/model"
)

func TestBuildFailoverCandidatesOrderAndDedup(t *testing.T) {
	cfg := &model.AgentConfig{
		Server:              "nzzz.yp.fyi:20070",
		ClientSecret:        "secret-1",
		UUID:                "00000000-0000-0000-0000-000000000001",
		FallbackServer:      "relay-legacy.example:20070",
		FallbackServers: []model.FallbackEndpoint{
			{Server: "bak.nzzz.yp.fyi:443", TLS: true, Standby: true},
			{Server: "relay-us.example:20070"},
			{Server: "relay-hk.example:20070"},
			{Server: "NZZZ.YP.FYI:20070"},            // duplicate of primary
			{Server: "relay-us.example:20070"},       // duplicate relay
			{Server: "bak.nzzz.yp.fyi:443", Standby: true}, // duplicate standby
		},
	}
	primary := connectionConfigTuple{Server: cfg.Server}
	got := buildFailoverCandidates(primary, cfg)
	want := []struct {
		server  string
		primary bool
		standby bool
		tls     bool
	}{
		{"nzzz.yp.fyi:20070", true, false, false},
		{"relay-legacy.example:20070", false, false, false},
		{"relay-us.example:20070", false, false, false},
		{"relay-hk.example:20070", false, false, false},
		{"bak.nzzz.yp.fyi:443", false, true, true},
	}
	if len(got) != len(want) {
		t.Fatalf("candidates len = %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Tuple.Server != w.server || got[i].IsPrimary != w.primary || got[i].IsStandby != w.standby || got[i].Tuple.TLS != w.tls {
			t.Fatalf("candidate[%d] = %+v, want %+v", i, got[i], w)
		}
	}
}

func TestFailoverSelectorLadderAndRecovery(t *testing.T) {
	candidates := []failoverCandidate{
		{Tuple: connectionConfigTuple{Server: "primary:20070"}, IsPrimary: true},
		{Tuple: connectionConfigTuple{Server: "relay-us:20070"}},
		{Tuple: connectionConfigTuple{Server: "relay-hk:20070"}},
		{Tuple: connectionConfigTuple{Server: "standby:20070"}, IsStandby: true},
	}
	var sel failoverSelector

	// Primary stays active on first failure, using fast retry when backups exist
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "primary:20070" {
		t.Fatalf("initial = %s", c.Tuple.Server)
	}
	if fast := sel.recordConnectFailure(candidates); !fast {
		t.Fatal("first primary failure should use fast retry when backup candidates exist")
	}
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "primary:20070" {
		t.Fatalf("after 1 primary failure = %s, want primary", c.Tuple.Server)
	}
	// Single-endpoint setup (no backups) keeps normal backoff delay
	var singleSel failoverSelector
	if fast := singleSel.recordConnectFailure(candidates[:1]); fast {
		t.Fatal("single-endpoint setup without backups must not fast-retry")
	}

	// Second primary failure switches immediately to Relay US
	if fast := sel.recordConnectFailure(candidates); !fast {
		t.Fatal("second primary failure should fast-switch to relay-us")
	}
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "relay-us:20070" {
		t.Fatalf("expected relay-us, got %s", c.Tuple.Server)
	}

	// Relay US fails -> Relay HK -> Standby
	if fast := sel.recordConnectFailure(candidates); !fast {
		t.Fatal("relay-us failure should fast-switch to relay-hk")
	}
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "relay-hk:20070" {
		t.Fatalf("expected relay-hk, got %s", c.Tuple.Server)
	}
	if fast := sel.recordConnectFailure(candidates); !fast {
		t.Fatal("relay-hk failure should fast-switch to standby")
	}
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "standby:20070" || !c.IsStandby {
		t.Fatalf("expected standby, got %+v", c)
	}

	// Planned primary recovery resets cleanly back to primary
	sel.recordConnected()
	sel.recordSessionEnded(errPrimaryRecovered, false)
	if c := sel.selectCandidate(candidates); c.Tuple.Server != "primary:20070" {
		t.Fatalf("after recovery = %s, want primary", c.Tuple.Server)
	}
}

func TestPrimaryRecoveryProbeWaitsForInteractiveSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var interactive atomic.Bool
	interactive.Store(true)
	var probes atomic.Int32
	recovered := make(chan struct{}, 1)

	go startPrimaryRecoveryProbe(
		ctx,
		15*time.Millisecond,
		2,
		func(context.Context) bool {
			probes.Add(1)
			return true
		},
		func() bool {
			return interactive.Load()
		},
		func() {
			recovered <- struct{}{}
		},
	)

	// Wait through several successful probes while interactive terminal is active
	time.Sleep(70 * time.Millisecond)
	select {
	case <-recovered:
		t.Fatal("must not fail back while interactive session is active")
	default:
	}
	if probes.Load() < 2 {
		t.Fatalf("expected >=2 probes, got %d", probes.Load())
	}

	// Close interactive session -> next tick should immediately trigger failback
	interactive.Store(false)
	select {
	case <-recovered:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected failback once interactive session ended")
	}
}

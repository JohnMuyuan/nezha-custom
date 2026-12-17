package singleton

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/nezhahq/nezha/model"
)

func TestAIOpsOnlineRecoveryNotificationAndUDPOnly(t *testing.T) {
	now := time.Now()
	srv := &model.Server{
		Common:     model.Common{ID: 77},
		Name:       "hinet-test",
		UUID:       "472b4f90-2c95-3fbe-1ba4-8085d74f3e1a",
		GeoIP:      &model.GeoIP{CountryCode: "tw", IP: model.IP{IPv4Addr: "1.2.3.4"}},
		LastActive: now.Add(-10 * time.Minute),
		Host:       &model.Host{MemTotal: 1000},
		State:      &model.HostState{CPU: 99, MemUsed: 990},
	}
	model.InitServer(srv)

	// UDP heartbeat keeps server online when TCP Reporting is false, and marks UDPOnly=true.
	require.False(t, buildServerBrief(srv, now).Online)
	require.True(t, srv.RecordUDPHeartbeat(now.Add(-5*time.Second)))
	brief := buildServerBrief(srv, now)
	require.True(t, brief.Online)
	require.True(t, brief.UDPOnly)

	// Wire minimal ServerShared & AIOpsClass (no DB required).
	prevServers := ServerShared
	prevDB := DB
	defer func() {
		ServerShared = prevServers
		DB = prevDB
	}()
	DB = nil
	ServerShared = &ServerClass{
		class:    class[uint64, *model.Server]{list: make(map[uint64]*model.Server)},
		uuidToID: make(map[string]uint64),
	}
	ServerShared.Update(srv, srv.UUID)

	var (
		mu   sync.Mutex
		msgs []string
		done = make(chan struct{}, 4)
	)
	ao := &AIOpsClass{
		cfg: model.AIOpsConfig{
			ID:                   1,
			Enabled:              true,
			OnlineRecoveryNotify: true,
			PatrolIntervalMin:    3,
			OfflineThresholdMin:  5,
			CooldownMin:          60,
			CPUThreshold:         80,
		},
		anomalyStreak:    make(map[string]int),
		cooldownUntil:    map[string]time.Time{"77:offline": now.Add(50 * time.Minute)},
		everSeenOnline:   map[uint64]time.Time{77: now.Add(-10 * time.Minute)},
		offlineAlertedAt: map[uint64]time.Time{77: now.Add(-10 * time.Minute)},
		alertSender: func(_ model.AIOpsConfig, _ *model.Server, message string) {
			mu.Lock()
			msgs = append(msgs, message)
			mu.Unlock()
			done <- struct{}{}
		},
	}

	ao.RunSentinelTick()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected recovery alert to be sent")
	}

	mu.Lock()
	require.Len(t, msgs, 1)
	require.Contains(t, msgs[0], "已恢复上线")
	mu.Unlock()

	ao.sentinelMu.Lock()
	_, stillAlerted := ao.offlineAlertedAt[77]
	_, stillCooldown := ao.cooldownUntil["77:offline"]
	ao.sentinelMu.Unlock()
	require.False(t, stillAlerted)
	require.False(t, stillCooldown)

	// Re-running tick must not emit a duplicate recovery notice.
	ao.RunSentinelTick()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	require.Len(t, msgs, 1)
	mu.Unlock()
}

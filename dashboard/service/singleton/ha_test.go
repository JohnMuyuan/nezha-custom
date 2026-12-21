package singleton

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nezhahq/nezha/model"
)

func setupHATestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "ha-test.db")
	db, err := gorm.Open(openSQLiteDialector(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(
		&model.User{},
		&model.PasskeyCredential{},
		&model.TrustedDevice{},
		&model.Server{},
		&model.ServerSnapshot{},
		&model.ServerGroup{},
		&model.ServerGroupServer{},
		&model.AgentRelayNode{},
		&model.AgentRelayRoute{},
		&model.OnlineSession{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func makeTestServer(id uint64, cc string, lastActive time.Time) *model.Server {
	s := &model.Server{
		Common: model.Common{ID: id},
		Name:   "srv",
		GeoIP:  &model.GeoIP{CountryCode: cc},
	}
	model.InitServer(s)
	if !lastActive.IsZero() {
		s.RecordUDPHeartbeat(lastActive)
	}
	return s
}

func TestHAGuardOutboundFailureTripsBreakerAndProtectsUptime(t *testing.T) {
	origConf := Conf
	origGuard := HAGuardShared
	t.Cleanup(func() {
		Conf = origConf
		HAGuardShared = origGuard
	})
	Conf = &ConfigClass{Config: &model.Config{}}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var notifMu sync.Mutex
	var notifs []string
	g := NewHAGuard()
	g.nowFn = func() time.Time { return now }
	g.dialFn = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, errors.New("network unreachable")
	}
	g.notifyFn = func(text string) bool {
		notifMu.Lock()
		notifs = append(notifs, text)
		notifMu.Unlock()
		return true
	}
	HAGuardShared = g

	g.RunSelfCheckOnce()
	suppressed, reason := g.SuppressesOfflineAlerts()
	if !suppressed || !strings.Contains(reason, "0/3") {
		t.Fatalf("expected breaker open with 0/3 reason, got suppressed=%v reason=%q", suppressed, reason)
	}
	if !g.ProtectsOnlineHistory() {
		t.Fatal("expected ProtectsOnlineHistory=true when breaker open")
	}

	// Outbound recovers -> enters grace -> after 60s closes cleanly
	g.dialFn = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	g.RunSelfCheckOnce()
	servers := map[uint64]*model.Server{
		1: makeTestServer(1, "US", now),
		2: makeTestServer(2, "HK", now),
	}
	g.ObserveFleetTick(servers, now.Add(5*time.Second))
	_, _, _, _, state, _, _, _, _, _, _, _, _ := g.Snapshot()
	if state != model.HABreakerStateGrace {
		t.Fatalf("expected grace state after outbound recovery, got %s", state)
	}
	if !g.ProtectsOnlineHistory() {
		t.Fatal("expected uptime still protected during grace window")
	}

	now = now.Add(70 * time.Second)
	for _, s := range servers {
		s.RecordUDPHeartbeat(now)
	}
	g.ObserveFleetTick(servers, now)
	_, _, _, _, state, _, _, _, _, _, _, _, _ = g.Snapshot()
	if state != model.HABreakerStateClosed {
		t.Fatalf("expected closed state after grace window, got %s", state)
	}
	if g.ProtectsOnlineHistory() {
		t.Fatal("expected ProtectsOnlineHistory=false after close")
	}
}

func TestHAGuardCorrelatedMassDisconnectVsSingleServer(t *testing.T) {
	origConf := Conf
	t.Cleanup(func() { Conf = origConf })
	Conf = &ConfigClass{Config: &model.Config{}}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	g := NewHAGuard()
	g.nowFn = func() time.Time { return now }
	g.notifyFn = func(string) bool { return true }

	// Seed 10 online servers across US, HK, JP
	fleet := map[uint64]*model.Server{}
	ccs := []string{"US", "US", "US", "HK", "HK", "HK", "JP", "JP", "CN", "TW"}
	for i := 1; i <= 10; i++ {
		fleet[uint64(i)] = makeTestServer(uint64(i), ccs[i-1], now)
	}
	g.ObserveFleetTick(fleet, now)

	// 1 single server drops -> MUST NOT trip breaker
	g.RecordServerDisconnect(1, "US", now.Add(5*time.Second))
	if sup, _ := g.SuppressesOfflineAlerts(); sup {
		t.Fatal("single server disconnect must NOT trip storm breaker")
	}

	// 3 more servers in different regions drop within 45s (total 4/10 = 40% >= 35%, 3 countries >= 2) -> trips!
	g.RecordServerDisconnect(4, "HK", now.Add(8*time.Second))
	g.RecordServerDisconnect(7, "JP", now.Add(10*time.Second))
	g.RecordServerDisconnect(9, "CN", now.Add(12*time.Second))
	if sup, reason := g.SuppressesOfflineAlerts(); !sup {
		t.Fatalf("expected correlated multi-region drop to trip breaker, reason=%q", reason)
	}
}

func TestHAStandbyHotSyncAndWatchdog(t *testing.T) {
	origDB := DB
	origConf := Conf
	origServerShared := ServerShared
	origStandby := HAStandbyShared
	origDBPath := DatabaseFilePath
	t.Cleanup(func() {
		DB = origDB
		Conf = origConf
		ServerShared = origServerShared
		HAStandbyShared = origStandby
		DatabaseFilePath = origDBPath
	})

	// 1. Primary builds sync payload
	primaryDB := setupHATestDB(t)
	DB = primaryDB
	Conf = &ConfigClass{Config: &model.Config{
		ConfigForGuests: model.ConfigForGuests{SiteName: "PrimaryPanel", Language: "zh_CN"},
		AgentSecretKey:  "global-agent-secret-0123456789ab",
		HA: model.HAConf{
			StandbyMode:      false,
			StandbySyncToken: "super-secret-ha-sync-token-123456",
		},
	}}
	admin := model.User{
		Common:            model.Common{ID: 1},
		Username:          "admin",
		Password:          "$2a$10$hash",
		Role:              model.RoleAdmin,
		AgentSecret:       "user-agent-secret-0123456789abcd",
		PasskeyUserHandle: "handle-abc",
		PasskeyOnly:       true,
	}
	if err := primaryDB.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	pk := model.PasskeyCredential{
		ID:             1,
		UserID:         1,
		CredentialID:   "cred-id-123",
		PublicKey:      []byte{0x01, 0x02, 0x03, 0x04},
		AAGUID:         "00000000-0000-0000-0000-000000000000",
		TransportsJSON: `["internal"]`,
		BackupEligible: true,
		BackupState:    true,
		Name:           "Windows Hello",
	}
	if err := primaryDB.Create(&pk).Error; err != nil {
		t.Fatal(err)
	}
	td := model.TrustedDevice{
		ID:         1,
		UserID:     1,
		TokenHash:  strings.Repeat("a", 64),
		DeviceName: "Desktop",
		ExpiresAt:  time.Now().Add(24 * time.Hour),
		LastUsedAt: time.Now(),
	}
	if err := primaryDB.Create(&td).Error; err != nil {
		t.Fatal(err)
	}
	srv := model.Server{Common: model.Common{ID: 22, UserID: 1}, Name: "BWG", UUID: "00000000-0000-0000-0000-000000000022"}
	if err := primaryDB.Create(&srv).Error; err != nil {
		t.Fatal(err)
	}

	primarySyncer := NewHAStandbyClass()
	payload, err := primarySyncer.BuildSyncPayload()
	if err != nil {
		t.Fatalf("BuildSyncPayload: %v", err)
	}
	payload.Telegram = &model.HASyncTelegram{Endpoint: "https://api.telegram.org", BotToken: "bot-tok", ChatIDs: []int64{12345}}

	// 2. Standby verifies HMAC and applies hot sync without losing live server state
	standbyDB := setupHATestDB(t)
	DB = standbyDB
	DatabaseFilePath = filepath.Join(t.TempDir(), "standby.db")
	Conf = &ConfigClass{Config: &model.Config{
		HA: model.HAConf{
			StandbyMode:          true,
			StandbySyncToken:     "super-secret-ha-sync-token-123456",
			StandbyPublicURL:     "https://bak.nzzz.yp.fyi",
			PrimaryFailThreshold: 2,
		},
	}}
	ServerShared = NewServerClass()
	standby := NewHAStandbyClass()
	HAStandbyShared = standby

	body := []byte(`{"test":1}`)
	ts := time.Now().Unix()
	sig := SignHASyncBody(Conf.HA.StandbySyncToken, ts, body)
	if err := standby.VerifySyncSignature(strings.TrimSpace(time.Unix(ts, 0).Format("")), sig, body); err == nil {
		t.Fatal("expected invalid timestamp rejection")
	}
	if err := standby.VerifySyncSignature(strconvFormat(ts), sig, body); err != nil {
		t.Fatalf("expected valid signature, got %v", err)
	}
	if err := standby.VerifySyncSignature(strconvFormat(ts), "deadbeef", body); err == nil {
		t.Fatal("expected bad signature rejection")
	}

	if err := standby.ApplySyncPayload(payload); err != nil {
		t.Fatalf("ApplySyncPayload: %v", err)
	}

	// Verify Passkey PublicKey and TrustedDevice TokenHash survived JSON sync intact
	var gotPK model.PasskeyCredential
	if err := standbyDB.First(&gotPK, 1).Error; err != nil {
		t.Fatalf("read synced passkey: %v", err)
	}
	if !bytes.Equal(gotPK.PublicKey, pk.PublicKey) || gotPK.UserID != 1 {
		t.Fatalf("synced passkey mismatch: pubkey=%x uid=%d", gotPK.PublicKey, gotPK.UserID)
	}
	var gotTD model.TrustedDevice
	if err := standbyDB.First(&gotTD, 1).Error; err != nil {
		t.Fatalf("read synced trusted device: %v", err)
	}
	if gotTD.TokenHash != td.TokenHash || gotTD.UserID != 1 {
		t.Fatalf("synced trusted device mismatch: hash=%s uid=%d", gotTD.TokenHash, gotTD.UserID)
	}
	if gotSrv, ok := ServerShared.Get(22); !ok || gotSrv.Name != "BWG" {
		t.Fatalf("ServerShared hot sync failed: ok=%v srv=%+v", ok, gotSrv)
	}

	// Verify Watchdog alerts on consecutive Primary failures and recovers
	var primaryUp bool
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !primaryUp {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","mode":"primary"}`))
	}))
	defer tsSrv.Close()
	Conf.HA.PrimaryHealthURL = tsSrv.URL

	alertCh := make(chan string, 4)
	standby.notifyFn = func(text string) bool {
		alertCh <- text
		return true
	}

	standby.CheckPrimaryOnce(context.Background())
	select {
	case msg := <-alertCh:
		t.Fatalf("should not alert on first failure: %s", msg)
	case <-time.After(30 * time.Millisecond):
	}

	standby.CheckPrimaryOnce(context.Background())
	select {
	case msg := <-alertCh:
		if !strings.Contains(msg, "主母鸡失联") || !strings.Contains(msg, "https://bak.nzzz.yp.fyi") {
			t.Fatalf("unexpected down alert: %s", msg)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected primary down Telegram alert after threshold")
	}

	primaryUp = true
	standby.CheckPrimaryOnce(context.Background())
	select {
	case msg := <-alertCh:
		if !strings.Contains(msg, "主母鸡已恢复") {
			t.Fatalf("unexpected recovery alert: %s", msg)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected primary recovery Telegram alert")
	}
}

func strconvFormat(v int64) string {
	return time.Unix(v, 0).UTC().Format("2006")[0:0] + func(n int64) string {
		if n == 0 {
			return "0"
		}
		var buf [24]byte
		i := len(buf)
		for n > 0 {
			i--
			buf[i] = byte('0' + n%10)
			n /= 10
		}
		return string(buf[i:])
	}(v)
}

func TestBuildFailoverPoolOrderAndExclusion(t *testing.T) {
	origDB := DB
	origConf := Conf
	t.Cleanup(func() {
		DB = origDB
		Conf = origConf
	})

	db := setupHATestDB(t)
	DB = db
	Conf = &ConfigClass{Config: &model.Config{
		ConfigDashboard: model.ConfigDashboard{InstallHost: "nzzz.yp.fyi:20070"},
		ListenPort:      20070,
		HA: model.HAConf{
			StandbyAgentEndpoint: "bak.nzzz.yp.fyi:20070",
		},
	}}
	if err := db.Create(&model.AgentRelayNode{ServerID: 22, PublicHost: "104.224.155.214", ListenPort: 20070, Mode: model.RelayModeTCPUDP, Enabled: true, Status: model.RelayNodeStatusActive}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AgentRelayNode{ServerID: 10, PublicHost: "154.83.87.50", ListenPort: 20070, Mode: model.RelayModeTCPUDP, Enabled: true, Status: model.RelayNodeStatusActive}).Error; err != nil {
		t.Fatal(err)
	}

	ar := NewAgentRelayClass()
	// Normal direct server (#2) gets Relay #22 -> Relay #10 -> Standby
	pool := ar.BuildFailoverPoolForServer(2, "nzzz.yp.fyi:20070")
	if len(pool) != 3 || pool[0].Server != "104.224.155.214:20070" || pool[1].Server != "154.83.87.50:20070" || pool[2].Server != "bak.nzzz.yp.fyi:20070" || !pool[2].Standby {
		t.Fatalf("unexpected pool for direct server: %+v", pool)
	}
	// Relay #22 itself must exclude itself to avoid self-loop, getting Relay #10 -> Standby
	relayPool := ar.BuildFailoverPoolForServer(22, "nzzz.yp.fyi:20070")
	if len(relayPool) != 2 || relayPool[0].Server != "154.83.87.50:20070" || relayPool[1].Server != "bak.nzzz.yp.fyi:20070" {
		t.Fatalf("unexpected pool for relay #22: %+v", relayPool)
	}
	// Server #37 routed via Relay #22 gets other active relays (Relay #10) FIRST -> Direct -> Standby
	routedPool := ar.BuildFailoverPoolForServer(37, "104.224.155.214:20070")
	if len(routedPool) != 3 || routedPool[0].Server != "154.83.87.50:20070" || routedPool[1].Server != "nzzz.yp.fyi:20070" || routedPool[2].Server != "bak.nzzz.yp.fyi:20070" {
		t.Fatalf("unexpected pool for routed server #37: %+v", routedPool)
	}
}

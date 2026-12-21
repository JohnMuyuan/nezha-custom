package singleton

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nezhahq/nezha/model"
)

func TestOnlineHistoryStartupBridgeAndFlush(t *testing.T) {
	origDB, origConf, origStandby := DB, Conf, HAStandbyShared
	t.Cleanup(func() {
		DB = origDB
		Conf = origConf
		HAStandbyShared = origStandby
	})
	DB = setupHATestDB(t)
	Conf = &ConfigClass{Config: &model.Config{}}
	HAStandbyShared = nil

	now := time.Now().UTC()

	// 1. Flush persists observed timestamp immediately (eliminating 30s shutdown lag)
	r0 := NewOnlineHistoryRecorder()
	r0.RecordOnline(10, now.Add(-4*time.Minute))
	r0.RecordOnline(10, now.Add(-3*time.Minute-40*time.Second)) // within 30s throttle -> not persisted yet
	r0.Flush()

	var flushed model.OnlineSession
	if err := DB.Where("server_id = ?", 10).First(&flushed).Error; err != nil {
		t.Fatalf("load flushed session: %v", err)
	}
	if flushed.LastActiveAt.Before(now.Add(-3*time.Minute - 45*time.Second)) {
		t.Fatalf("expected Flush() to persist latest observed time, got %v", flushed.LastActiveAt)
	}

	// 2. Simulate a 2-minute Primary outage + 90s slow failback: server 10 was ongoing before stop.
	r1 := NewOnlineHistoryRecorder()
	// restoreOngoingSessions closed server 10 because 3m40s > 30s, but recorded a startup bridge anchor.
	var afterBoot model.OnlineSession
	_ = DB.First(&afterBoot, flushed.ID).Error
	if afterBoot.Ongoing {
		t.Fatal("expected stale session closed at boot before reconnect")
	}

	// Server 10 returns 90s after boot -> seamlessly bridges original row (still 1 row total!)
	r1.RecordOnline(10, now.Add(90*time.Second))
	var rows []model.OnlineSession
	_ = DB.Where("server_id = ?", 10).Find(&rows).Error
	if len(rows) != 1 || !rows[0].Ongoing || !rows[0].EndedAt.IsZero() {
		t.Fatalf("expected server 10 bridged seamlessly into 1 ongoing row, got %+v", rows)
	}

	// Bridged session tolerates a 60s re-settling blip (like #11) without closing during startup grace
	r1.SweepStale(now.Add(150*time.Second), func(uint64) (time.Time, bool) {
		return now.Add(90 * time.Second), true
	})
	_ = DB.First(&afterBoot, flushed.ID).Error
	if !afterBoot.Ongoing {
		t.Fatal("expected bridged session to survive 60s settling blip during startup grace window")
	}
}

func TestOnlineHistoryLongOutageBridgedOnlyByStandbyPresence(t *testing.T) {
	origDB, origConf, origStandby := DB, Conf, HAStandbyShared
	t.Cleanup(func() {
		DB = origDB
		Conf = origConf
		HAStandbyShared = origStandby
	})
	DB = setupHATestDB(t)
	Conf = &ConfigClass{Config: &model.Config{}}

	now := time.Now().UTC()
	outageStart := now.Add(-2 * time.Hour) // 2-hour Primary outage (> 15m local max gap!)

	// Both server 1 and server 2 were online right before the 2-hour Primary outage
	s1 := model.OnlineSession{ServerID: 1, StartedAt: outageStart.Add(-time.Hour), LastActiveAt: outageStart, Ongoing: true}
	s2 := model.OnlineSession{ServerID: 2, StartedAt: outageStart.Add(-time.Hour), LastActiveAt: outageStart, Ongoing: true}
	if err := DB.Create(&s1).Error; err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if err := DB.Create(&s2).Error; err != nil {
		t.Fatalf("create s2: %v", err)
	}

	// Standby saw ONLY server 1 alive during the 2-hour outage (server 2 really died!)
	standbySvc := NewHAStandbyClass()
	standbySvc.fetchedPresence = map[uint64]model.HAStandbyPresenceEntry{
		1: {
			ServerID:  1,
			FirstSeen: outageStart.Add(30 * time.Second),
			LastSeen:  now.Add(-20 * time.Second),
		},
	}
	HAStandbyShared = standbySvc

	r := NewOnlineHistoryRecorder()
	// Both reconnect 30s after Primary recovers
	r.RecordOnline(1, now.Add(30*time.Second))
	r.RecordOnline(2, now.Add(30*time.Second))

	var rows1, rows2 []model.OnlineSession
	_ = DB.Where("server_id = ?", 1).Order("id ASC").Find(&rows1).Error
	_ = DB.Where("server_id = ?", 2).Order("id ASC").Find(&rows2).Error

	if len(rows1) != 1 || !rows1[0].Ongoing {
		t.Fatalf("expected server 1 (proven alive on Standby) bridged across 2h outage, got %+v", rows1)
	}
	if len(rows2) != 2 || rows2[0].Ongoing || !rows2[1].Ongoing {
		t.Fatalf("expected server 2 (NOT on Standby) to keep accurate 2h offline gap, got %+v", rows2)
	}
}

func TestHAStandbyPresenceHMACFetch(t *testing.T) {
	origConf := Conf
	t.Cleanup(func() { Conf = origConf })

	token := "test-sync-token-0123456789abcdef"
	fixedNow := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)

	// Standby side records presence
	Conf = &ConfigClass{Config: &model.Config{}}
	Conf.HA.StandbyMode = true
	Conf.HA.StandbySyncToken = token
	standby := NewHAStandbyClass()
	standby.nowFn = func() time.Time { return fixedNow }
	standby.RecordStandbyPresence(26, fixedNow.Add(-2*time.Minute))
	standby.RecordStandbyPresence(26, fixedNow.Add(-10*time.Second))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ha/standby-presence" {
			http.NotFound(w, r)
			return
		}
		// Switch Conf temporarily to standby mode for signature check
		Conf.HA.StandbyMode = true
		if err := standby.VerifySyncSignature(r.Header.Get(haHeaderTimestamp), r.Header.Get(haHeaderSignature), nil); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		resp := model.CommonResponse[model.HAStandbyPresenceResponse]{
			Success: true,
			Data:    standby.BuildStandbyPresence(),
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	// Primary side fetches presence via HMAC-signed GET
	Conf = &ConfigClass{Config: &model.Config{}}
	Conf.HA.StandbyMode = false
	Conf.HA.StandbySyncURL = srv.URL
	Conf.HA.StandbySyncToken = token
	primary := NewHAStandbyClass()
	primary.nowFn = func() time.Time { return fixedNow }
	if err := primary.FetchStandbyPresence(context.Background()); err != nil {
		t.Fatalf("FetchStandbyPresence failed: %v", err)
	}
	if !primary.WasAliveOnStandby(26, fixedNow.Add(-3*time.Minute), fixedNow) {
		t.Fatal("expected WasAliveOnStandby=true for server 26")
	}
	if primary.WasAliveOnStandby(99, fixedNow.Add(-3*time.Minute), fixedNow) {
		t.Fatal("expected WasAliveOnStandby=false for unseen server 99")
	}
}

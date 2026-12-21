package singleton

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nezhahq/nezha/model"
)

func TestAdvanceAutoRenewalPublicNoteCases(t *testing.T) {
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, shanghai)

	t.Run("monthly rollover with month-end UTC date preserves +08:00 1st without drift", func(t *testing.T) {
		// #11 TW E5: start 2026-07-01 +08, end 2026-08-01 +08 -> should become 2026-12-01 +08 ~ 2027-01-01 +08
		raw := `{"billingDataMod":{"startDate":"2026-06-30T16:00:00.000Z","endDate":"2026-07-31T16:00:00.000Z","autoRenewal":"1","cycle":"Month","amount":"$1"},"planDataMod":{"bandwidth":"1000Mbps","trafficVol":"500GB/Mouth","trafficType":"2","IPv4":"1","IPv6":"1","networkRoute":"动态家宽 & 测试","extra":"Wap.ac"}}`
		next, changed := AdvanceAutoRenewalPublicNote(raw, now)
		if !changed {
			t.Fatal("expected monthly note to advance")
		}
		if strings.Contains(next, `\u0026`) {
			t.Fatalf("expected unescaped HTML characters in JSON, got %s", next)
		}
		var parsed map[string]map[string]string
		if err := json.Unmarshal([]byte(next), &parsed); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if parsed["billingDataMod"]["startDate"] != "2026-11-30T16:00:00.000Z" {
			t.Fatalf("unexpected startDate: %s", parsed["billingDataMod"]["startDate"])
		}
		if parsed["billingDataMod"]["endDate"] != "2026-12-31T16:00:00.000Z" {
			t.Fatalf("unexpected endDate: %s", parsed["billingDataMod"]["endDate"])
		}
		if parsed["planDataMod"]["extra"] != "Wap.ac" || parsed["planDataMod"]["networkRoute"] != "动态家宽 & 测试" {
			t.Fatalf("planDataMod altered: %+v", parsed["planDataMod"])
		}
		// Strict schema: only billingDataMod and planDataMod keys
		if len(parsed) != 2 {
			t.Fatalf("expected strictly 2 top-level keys, got %d: %s", len(parsed), next)
		}
	})

	t.Run("yearly rollover heals past year and inverted startDate", func(t *testing.T) {
		// #33 USBGP ECO: inverted startDate 2027-04-06, endDate 2026-04-06
		raw := `{"billingDataMod":{"startDate":"2027-04-06T16:00:00.000Z","endDate":"2026-04-06T16:00:00.000Z","autoRenewal":"1","cycle":"Year","amount":"$12"},"planDataMod":{"extra":"Lain.sh"}}`
		next, changed := AdvanceAutoRenewalPublicNote(raw, now)
		if !changed {
			t.Fatal("expected yearly note to advance")
		}
		var parsed map[string]map[string]string
		if err := json.Unmarshal([]byte(next), &parsed); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if parsed["billingDataMod"]["startDate"] != "2026-04-06T16:00:00.000Z" || parsed["billingDataMod"]["endDate"] != "2027-04-06T16:00:00.000Z" {
			t.Fatalf("unexpected healed dates: %+v", parsed["billingDataMod"])
		}
	})

	t.Run("half-year advances by 6 months not 12 months", func(t *testing.T) {
		raw := `{"billingDataMod":{"startDate":"2026-01-10T00:00:00+08:00","endDate":"2026-07-10T00:00:00+08:00","autoRenewal":"1","cycle":"半年","amount":"¥100"}}`
		next, changed := AdvanceAutoRenewalPublicNote(raw, now)
		if !changed {
			t.Fatal("expected half-year note to advance")
		}
		var parsed map[string]map[string]string
		_ = json.Unmarshal([]byte(next), &parsed)
		if parsed["billingDataMod"]["startDate"] != "2026-07-10T00:00:00+08:00" || parsed["billingDataMod"]["endDate"] != "2027-01-10T00:00:00+08:00" {
			t.Fatalf("expected 6-month rollover to 2027-01-10, got %+v", parsed["billingDataMod"])
		}
		days, exp, _, _, _, ok := ParseBillingExpiryDays(raw, now)
		if !ok || exp.Format("2006-01-02") != "2027-01-10" || days != 20 {
			t.Fatalf("ParseBillingExpiryDays half-year mismatch: days=%d exp=%s ok=%v", days, exp.Format("2006-01-02"), ok)
		}
	})

	t.Run("clamped 31st monthly rollover does not overflow February", func(t *testing.T) {
		febNow := time.Date(2026, 2, 15, 10, 0, 0, 0, shanghai)
		raw := `{"billingDataMod":{"startDate":"2025-12-31","endDate":"2026-01-31","autoRenewal":"1","cycle":"Month","amount":"¥10"}}`
		next, changed := AdvanceAutoRenewalPublicNote(raw, febNow)
		if !changed {
			t.Fatal("expected rollover to Feb 28")
		}
		var parsed map[string]map[string]string
		_ = json.Unmarshal([]byte(next), &parsed)
		if parsed["billingDataMod"]["startDate"] != "2026-01-31" || parsed["billingDataMod"]["endDate"] != "2026-02-28" {
			t.Fatalf("expected clamped Feb 28, got %+v", parsed["billingDataMod"])
		}
		// Stepping multiple months from Jan 31 -> Mar 31 retains original anchor day 31
		marNow := time.Date(2026, 3, 15, 10, 0, 0, 0, shanghai)
		nextMar, changedMar := AdvanceAutoRenewalPublicNote(raw, marNow)
		if !changedMar {
			t.Fatal("expected rollover to Mar 31")
		}
		_ = json.Unmarshal([]byte(nextMar), &parsed)
		if parsed["billingDataMod"]["startDate"] != "2026-02-28" || parsed["billingDataMod"]["endDate"] != "2026-03-31" {
			t.Fatalf("expected Mar 31 anchor preserved, got %+v", parsed["billingDataMod"])
		}
	})

	t.Run("tomorrow expiry untouched until midnight", func(t *testing.T) {
		// #25 DMIT: 2026-12-21T16:00:00.000Z == 2026-12-22 00:00:00 +08:00
		raw := `{"billingDataMod":{"endDate":"2026-12-21T16:00:00.000Z","startDate":"2025-12-21T16:00:00.000Z","cycle":"Year","autoRenewal":"1","amount":"$49.99"}}`
		if _, changed := AdvanceAutoRenewalPublicNote(raw, now); changed {
			t.Fatal("expected tomorrow expiry to remain unchanged today")
		}
		afterMidnight := time.Date(2026, 12, 22, 0, 1, 0, 0, shanghai)
		next, changed := AdvanceAutoRenewalPublicNote(raw, afterMidnight)
		if !changed {
			t.Fatal("expected rollover right after midnight on expiry day")
		}
		var parsed map[string]map[string]string
		_ = json.Unmarshal([]byte(next), &parsed)
		if parsed["billingDataMod"]["startDate"] != "2026-12-21T16:00:00.000Z" || parsed["billingDataMod"]["endDate"] != "2027-12-21T16:00:00.000Z" {
			t.Fatalf("unexpected post-midnight rollover: %+v", parsed["billingDataMod"])
		}
	})

	t.Run("untouched when autoRenewal disabled, permanent, one-time, or already future", func(t *testing.T) {
		cases := []string{
			`{"billingDataMod":{"endDate":"2026-05-01T16:00:00.000Z","autoRenewal":"0","cycle":"Month"}}`,
			`{"billingDataMod":{"endDate":"2026-05-01T16:00:00.000Z","cycle":"Month"}}`,
			`{"billingDataMod":{"endDate":"0000-00-00T23:59:59+08:00","autoRenewal":"1","cycle":"Year"}}`,
			`{"billingDataMod":{"endDate":"2026-05-01T16:00:00.000Z","autoRenewal":"1","cycle":"一次性"}}`,
			`{"billingDataMod":{"endDate":"2027-04-20T16:00:00.000Z","autoRenewal":"1","cycle":"Year"}}`,
			`plain text note`,
		}
		for _, tc := range cases {
			if out, changed := AdvanceAutoRenewalPublicNote(tc, now); changed || out != tc {
				t.Fatalf("expected %q to stay unchanged, got changed=%v out=%q", tc, changed, out)
			}
		}
	})
}

func TestRefreshAutoRenewalPublicNotesDBAndAIOpsBrief(t *testing.T) {
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	origDB, origServer, origLoc, origConf, origStandby := DB, ServerShared, Loc, Conf, HAStandbyShared
	t.Cleanup(func() {
		DB = origDB
		ServerShared = origServer
		Loc = origLoc
		Conf = origConf
		HAStandbyShared = origStandby
	})

	dbPath := filepath.Join(t.TempDir(), "billing-renewal.db")
	db, err := gorm.Open(openSQLiteDialector(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(&model.Server{}, &model.ServerSnapshot{}, &model.OnlineSession{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	staleNote := `{"billingDataMod":{"startDate":"2025-10-06T16:00:00.000Z","endDate":"2026-10-06T16:00:00.000Z","cycle":"Year","autoRenewal":"1","amount":"￥250"},"planDataMod":{"extra":"SADIDC"}}`
	manualExpired := `{"billingDataMod":{"startDate":"2025-10-06T16:00:00.000Z","endDate":"2026-10-06T16:00:00.000Z","cycle":"Year","autoRenewal":"0","amount":"￥100"},"planDataMod":{"extra":"Manual"}}`

	srvAuto := model.Server{Common: model.Common{ID: 26}, Name: "Sad-us plus CN2 Year", UUID: "uuid-26", PublicNote: staleNote}
	srvManual := model.Server{Common: model.Common{ID: 99}, Name: "Manual VPS", UUID: "uuid-99", PublicNote: manualExpired}
	if err := db.Create(&srvAuto).Error; err != nil {
		t.Fatalf("create srvAuto: %v", err)
	}
	if err := db.Create(&srvManual).Error; err != nil {
		t.Fatalf("create srvManual: %v", err)
	}

	DB = db
	Loc = shanghai
	Conf = &ConfigClass{Config: &model.Config{}}
	HAStandbyShared = nil
	ServerShared = NewServerClass()

	now := time.Date(2026, 12, 21, 15, 0, 0, 0, shanghai)
	updated := RefreshAutoRenewalPublicNotes(now)
	if updated != 1 {
		t.Fatalf("expected 1 server updated, got %d", updated)
	}

	// Verify DB row updated
	var dbRow model.Server
	if err := db.First(&dbRow, 26).Error; err != nil {
		t.Fatalf("reload db row: %v", err)
	}
	if !strings.Contains(dbRow.PublicNote, `"endDate":"2027-10-06T16:00:00.000Z"`) || !strings.Contains(dbRow.PublicNote, `"startDate":"2026-10-06T16:00:00.000Z"`) {
		t.Fatalf("db public_note not updated as expected: %s", dbRow.PublicNote)
	}

	// Verify in-memory ServerShared updated and second pass is idempotent (0 writes)
	memSrv, ok := ServerShared.Get(26)
	if !ok || memSrv.PublicNote != dbRow.PublicNote {
		t.Fatalf("in-memory ServerShared not synced with DB: mem=%q db=%q", memSrv.PublicNote, dbRow.PublicNote)
	}
	if second := RefreshAutoRenewalPublicNotes(now); second != 0 {
		t.Fatalf("expected second refresh to be no-op (0 updates), got %d", second)
	}

	// Verify manual server untouched
	var manualRow model.Server
	_ = db.First(&manualRow, 99).Error
	if manualRow.PublicNote != manualExpired {
		t.Fatalf("expected manual server untouched, got %s", manualRow.PublicNote)
	}

	// Verify AI Ops buildServerBrief exposes structured expiry metadata
	brief := buildServerBrief(memSrv, now)
	if brief.Vendor != "SADIDC" || brief.ExpiryDate != "2027-10-07" || !brief.AutoRenewal || brief.RemainDays == nil || *brief.RemainDays <= 280 {
		t.Fatalf("unexpected AI Ops brief billing metadata: %+v", brief)
	}

	// Verify Standby mode never mutates DB
	Conf.HA.StandbyMode = true
	if standbyUpdated := RefreshAutoRenewalPublicNotes(now.AddDate(2, 0, 0)); standbyUpdated != 0 {
		t.Fatalf("standby mode must never mutate notes, got %d", standbyUpdated)
	}
}

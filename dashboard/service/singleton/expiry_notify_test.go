package singleton

import (
	"strings"
	"testing"
	"time"

	"github.com/nezhahq/nezha/model"
)

func TestParseBillingExpiryDetailTimezoneAndVendor(t *testing.T) {
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	// 2026-12-12 09:00 +08:00
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, shanghai)

	// "2026-12-21T16:00:00.000Z" == 2026-12-22 00:00:00 +08:00 (10 days after 2026-12-12, NOT 9!)
	note := `{"billingDataMod":{"endDate":"2026-12-21T16:00:00.000Z","startDate":"2025-12-21T16:00:00.000Z","cycle":"Year","autoRenewal":"1","amount":"$49.99"},"planDataMod":{"extra":"DMIT"}}`
	days, exp, amt, cyc, vendor, autoRen, ok := ParseBillingExpiryDetail(note, now)
	if !ok {
		t.Fatal("expected valid billing parse")
	}
	if days != 10 {
		t.Fatalf("expected 10 days (UTC 16:00Z -> +08:00 next day 2026-12-22), got %d (exp=%s)", days, exp.Format("2006-01-02"))
	}
	if exp.Format("2006-01-02") != "2026-12-22" {
		t.Fatalf("expected expiry date 2026-12-22 in +08:00, got %s", exp.Format("2006-01-02"))
	}
	if amt != "$49.99" || cyc != "Year" || vendor != "DMIT" || !autoRen {
		t.Fatalf("unexpected parsed metadata: amt=%q cyc=%q vendor=%q autoRen=%v", amt, cyc, vendor, autoRen)
	}

	// Auto-renewal past monthly date rolls forward cleanly
	noteMonthly := `{"billingDataMod":{"endDate":"2026-07-14T16:00:00.000Z","cycle":"Month","autoRenewal":"1","amount":"¥5.94"},"planDataMod":{"extra":"喵云"}}`
	daysM, expM, _, _, vendorM, _, okM := ParseBillingExpiryDetail(noteMonthly, now)
	if !okM || expM.Format("2006-01-02") != "2026-12-15" || daysM != 3 || vendorM != "喵云" {
		t.Fatalf("expected rolled monthly expiry 2026-12-15 (3 days, 喵云), got days=%d exp=%s vendor=%q ok=%v", daysM, expM.Format("2006-01-02"), vendorM, okM)
	}
}

func TestExpiryAggregationModesAndDigestEmail(t *testing.T) {
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, shanghai)

	windowEntries := []ExpiryAlertEntry{
		{ServerID: 12, ServerName: "HiNet-Nano", Vendor: "喵云", RemainDays: 3, ExpiryDateStr: "2026-12-15", Amount: "¥5.94", Cycle: "Month", AutoRenewal: true, TriggerHit: true},
		{ServerID: 13, ServerName: "台湾Hinet NAT", Vendor: "Renet.tw", RemainDays: 5, ExpiryDateStr: "2026-12-17", Amount: "$2", Cycle: "Month", AutoRenewal: true, TriggerHit: false},
		{ServerID: 37, ServerName: "枣庄初级计划", Vendor: "lly", RemainDays: 3, ExpiryDateStr: "2026-12-15", Amount: "￥25", Cycle: "Month", AutoRenewal: true, TriggerHit: true},
	}

	// 1. node_window: since at least 1 hits a threshold (3d), ALL 3 in-window servers are aggregated together!
	cfg := defaultExpiryNotifyConfig()
	cfg.TriggerMode = model.ExpiryTriggerNodeWindow
	got := SelectExpiryEntriesForMode(cfg, windowEntries, false)
	if len(got) != 3 {
		t.Fatalf("node_window expected all 3 in-window servers aggregated, got %d", len(got))
	}

	// 1b. node_window with NO threshold hits today -> quiet (0 sent)
	noHitEntries := []ExpiryAlertEntry{windowEntries[1]}
	if gotQuiet := SelectExpiryEntriesForMode(cfg, noHitEntries, false); len(gotQuiet) != 0 {
		t.Fatalf("node_window with no exact hit expected 0, got %d", len(gotQuiet))
	}

	// 2. daily_digest sends even without exact node hit
	cfg.TriggerMode = model.ExpiryTriggerDailyDigest
	if gotDaily := SelectExpiryEntriesForMode(cfg, noHitEntries, false); len(gotDaily) != 1 {
		t.Fatalf("daily_digest expected 1, got %d", len(gotDaily))
	}

	// 3. node_exact sends only the 2 exact-hit servers
	cfg.TriggerMode = model.ExpiryTriggerNodeExact
	if gotExact := SelectExpiryEntriesForMode(cfg, windowEntries, false); len(gotExact) != 2 {
		t.Fatalf("node_exact expected 2 exact hits, got %d", len(gotExact))
	}

	// 4. Aggregated HTML email + Telegram card + MIME builder + cost subtotal
	cfg.EmailSubjectPrefix = "[我的探针]\r\nBcc: evil@example.com"
	subject, plain, htmlBody, tgHTML := buildAggregatedExpiryMessages("我的探针", cfg, windowEntries, now, false)
	if strings.ContainsAny(subject, "\r\n") {
		t.Fatalf("SMTP header injection not stripped from subject: %q", subject)
	}
	if !strings.Contains(subject, "共 3 台") {
		t.Fatalf("expected subject to show aggregated count 3, got %q", subject)
	}
	if !strings.Contains(plain, "¥30.94 + $2.00") {
		t.Fatalf("expected multi-currency renewal subtotal in plain text, got:\n%s", plain)
	}
	for _, want := range []string{"HiNet-Nano", "台湾Hinet NAT", "枣庄初级计划", "喵云", "Renet.tw", "¥30.94 + $2.00"} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("aggregated HTML email missing %q", want)
		}
		if !strings.Contains(tgHTML, want) {
			t.Fatalf("aggregated Telegram HTML missing %q", want)
		}
	}

	rawMIME := string(buildMIMEMultipartEmail("我的探针", "notice@yp.fyi", []string{"me@yp.fyi"}, subject, plain, htmlBody))
	if !strings.Contains(rawMIME, "multipart/alternative") || !strings.Contains(rawMIME, "text/plain") || !strings.Contains(rawMIME, "text/html") {
		t.Fatal("MIME message missing multipart/alternative plain+html parts")
	}

	// 5. Secret masking preservation on update
	en := &ExpiryNotifyClass{
		cfg: model.ExpiryNotifyConfig{
			ID:               1,
			SMTPPassword:     "super-secret-smtp-pass",
			TelegramBotToken: "123456:ABCDEF-REAL-TOKEN",
		},
	}
	form := model.ExpiryNotifyConfigUpdateForm{
		Enabled:          true,
		AlertDays:        "1, 7, 3, 0",
		SMTPPassword:     model.MaskSecret("super-secret-smtp-pass"),
		TelegramBotToken: "__CLEAR__",
	}
	next := en.applyFormToConfig(en.cfg, form)
	if next.SMTPPassword != "super-secret-smtp-pass" {
		t.Fatal("expected masked SMTP password to remain unchanged")
	}
	if next.TelegramBotToken != "" {
		t.Fatal("expected __CLEAR__ to clear TelegramBotToken")
	}
	if next.AlertDays != "7,3,1,0" {
		t.Fatalf("expected normalized alert days 7,3,1,0, got %q", next.AlertDays)
	}
}

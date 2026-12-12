package singleton

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nezhahq/nezha/model"
)

var ExpiryNotifyShared *ExpiryNotifyClass

type publicNoteBillingMod struct {
	StartDate   string `json:"startDate"`
	EndDate     string `json:"endDate"`
	AutoRenewal string `json:"autoRenewal"`
	Cycle       string `json:"cycle"`
	Amount      string `json:"amount"`
}

type publicNotePlanMod struct {
	Extra        string `json:"extra"`
	NetworkRoute string `json:"networkRoute"`
	Bandwidth    string `json:"bandwidth"`
	TrafficVol   string `json:"trafficVol"`
}

type publicNoteEnvelope struct {
	BillingDataMod *publicNoteBillingMod `json:"billingDataMod"`
	PlanDataMod    *publicNotePlanMod    `json:"planDataMod"`
}

type ExpiryAlertEntry struct {
	ServerID      uint64
	ServerName    string
	Vendor        string
	RemainDays    int
	ExpiryDateStr string
	Amount        string
	Cycle         string
	AutoRenewal   bool
	TriggerHit    bool
}

type ExpiryNotifyClass struct {
	mu      sync.RWMutex
	cfg     model.ExpiryNotifyConfig
	runLock sync.Mutex
}

func defaultExpiryNotifyConfig() model.ExpiryNotifyConfig {
	return model.ExpiryNotifyConfig{
		ID:               1,
		Enabled:          false,
		TriggerMode:      model.ExpiryTriggerNodeWindow,
		AlertDays:        "7,3,1,0",
		ScheduleHour:     9,
		ScheduleMinute:   0,
		IncludeOverdue:   true,
		SkipAutoRenewal:  false,
		EmailEnabled:     false,
		SMTPPort:         465,
		SMTPEncryption:   model.SMTPEncryptionSSL,
		TelegramEnabled:  false,
		UseAIOpsTelegram: true,
		TelegramEndpoint: "https://api.telegram.org",
	}
}

func NewExpiryNotifyClass() *ExpiryNotifyClass {
	en := &ExpiryNotifyClass{
		cfg: defaultExpiryNotifyConfig(),
	}
	en.loadConfigFromDB()
	return en
}

func (en *ExpiryNotifyClass) loadConfigFromDB() {
	if DB == nil {
		return
	}
	var row model.ExpiryNotifyConfig
	if err := DB.First(&row, 1).Error; err != nil {
		def := defaultExpiryNotifyConfig()
		// Smoothly migrate any legacy ThemeConfig.ExpiryNotify settings on first boot
		if Conf != nil {
			snap := Conf.SettingsSnapshot()
			if snap.ThemeConfig != nil {
				legacy := snap.ThemeConfig.ExpiryNotify
				if legacy.Enabled {
					def.Enabled = true
				}
				if strings.TrimSpace(legacy.AlertDays) != "" {
					def.AlertDays = strings.TrimSpace(legacy.AlertDays)
				}
				if legacy.CheckHour >= 0 && legacy.CheckHour <= 23 {
					def.ScheduleHour = legacy.CheckHour
				}
				if legacy.NotificationGroupID > 0 {
					def.NotificationGroupID = legacy.NotificationGroupID
				}
			}
		}
		_ = DB.Create(&def).Error
		en.mu.Lock()
		en.cfg = def
		en.mu.Unlock()
		return
	}
	normalizeExpiryConfig(&row)
	en.mu.Lock()
	en.cfg = row
	en.mu.Unlock()
}

func normalizeExpiryConfig(c *model.ExpiryNotifyConfig) {
	c.ID = 1
	switch c.TriggerMode {
	case model.ExpiryTriggerNodeWindow, model.ExpiryTriggerDailyDigest, model.ExpiryTriggerNodeExact:
	default:
		c.TriggerMode = model.ExpiryTriggerNodeWindow
	}
	if strings.TrimSpace(c.AlertDays) == "" {
		c.AlertDays = "7,3,1,0"
	}
	if c.ScheduleHour < 0 || c.ScheduleHour > 23 {
		c.ScheduleHour = 9
	}
	if c.ScheduleMinute < 0 || c.ScheduleMinute > 59 {
		c.ScheduleMinute = 0
	}
	if c.SMTPPort <= 0 || c.SMTPPort > 65535 {
		c.SMTPPort = 465
	}
	switch strings.ToLower(strings.TrimSpace(c.SMTPEncryption)) {
	case model.SMTPEncryptionSSL, model.SMTPEncryptionSTARTTLS, model.SMTPEncryptionNone:
		c.SMTPEncryption = strings.ToLower(strings.TrimSpace(c.SMTPEncryption))
	default:
		if c.SMTPPort == 587 {
			c.SMTPEncryption = model.SMTPEncryptionSTARTTLS
		} else if c.SMTPPort == 25 {
			c.SMTPEncryption = model.SMTPEncryptionNone
		} else {
			c.SMTPEncryption = model.SMTPEncryptionSSL
		}
	}
	ep := strings.TrimRight(strings.TrimSpace(c.TelegramEndpoint), "/")
	if ep == "" {
		ep = "https://api.telegram.org"
	}
	c.TelegramEndpoint = ep
}

func (en *ExpiryNotifyClass) GetConfigSnapshot() model.ExpiryNotifyConfig {
	en.mu.RLock()
	defer en.mu.RUnlock()
	return en.cfg
}

func currentLocation() *time.Location {
	if Loc != nil {
		return Loc
	}
	return time.Local
}

func (en *ExpiryNotifyClass) applyFormToConfig(base model.ExpiryNotifyConfig, form model.ExpiryNotifyConfigUpdateForm) model.ExpiryNotifyConfig {
	next := base
	next.ID = 1
	next.Enabled = form.Enabled
	next.TriggerMode = strings.TrimSpace(form.TriggerMode)
	next.AlertDays = normalizeAlertDaysString(form.AlertDays)
	next.ScheduleHour = form.ScheduleHour
	next.ScheduleMinute = form.ScheduleMinute
	next.IncludeOverdue = form.IncludeOverdue
	next.SkipAutoRenewal = form.SkipAutoRenewal

	next.EmailEnabled = form.EmailEnabled
	next.SMTPHost = strings.TrimSpace(form.SMTPHost)
	next.SMTPPort = form.SMTPPort
	next.SMTPEncryption = strings.TrimSpace(form.SMTPEncryption)
	next.SMTPUsername = strings.TrimSpace(form.SMTPUsername)
	if form.SMTPPassword == "__CLEAR__" {
		next.SMTPPassword = ""
	} else if !model.IsMaskedUnchanged(form.SMTPPassword, next.SMTPPassword) {
		next.SMTPPassword = form.SMTPPassword
	}
	next.EmailFrom = strings.TrimSpace(form.EmailFrom)
	next.EmailFromName = strings.TrimSpace(form.EmailFromName)
	next.EmailTo = strings.TrimSpace(form.EmailTo)
	next.EmailSubjectPrefix = strings.TrimSpace(form.EmailSubjectPrefix)

	next.TelegramEnabled = form.TelegramEnabled
	next.UseAIOpsTelegram = form.UseAIOpsTelegram
	if form.TelegramBotToken == "__CLEAR__" {
		next.TelegramBotToken = ""
	} else if !model.IsMaskedUnchanged(form.TelegramBotToken, next.TelegramBotToken) {
		next.TelegramBotToken = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(form.TelegramBotToken), "bot"))
	}
	next.TelegramEndpoint = strings.TrimSpace(form.TelegramEndpoint)
	next.TelegramChatIDs = strings.TrimSpace(form.TelegramChatIDs)
	next.NotificationGroupID = form.NotificationGroupID

	normalizeExpiryConfig(&next)
	return next
}

func (en *ExpiryNotifyClass) UpdateConfig(form model.ExpiryNotifyConfigUpdateForm) (model.ExpiryNotifyConfigView, error) {
	en.mu.Lock()
	next := en.applyFormToConfig(en.cfg, form)
	if DB != nil {
		if err := DB.Save(&next).Error; err != nil {
			en.mu.Unlock()
			return model.ExpiryNotifyConfigView{}, err
		}
	}
	en.cfg = next
	en.mu.Unlock()
	return en.BuildView(), nil
}

func (en *ExpiryNotifyClass) BuildView() model.ExpiryNotifyConfigView {
	cfg := en.GetConfigSnapshot()
	view := cfg.ToBaseView()

	loc := currentLocation()
	now := time.Now().In(loc)
	view.ServerTimezone = loc.String()
	if Conf != nil {
		view.SiteName = strings.TrimSpace(Conf.SiteName)
	}
	if view.SiteName == "" {
		view.SiteName = "Nezha Monitoring"
	}

	// Check AI Ops Telegram readiness so the UI can show one-click reuse status
	if AIOpsShared != nil {
		aiCfg := AIOpsShared.GetConfigSnapshot()
		chatIDs := parseAllowedTelegramIDs(aiCfg.TelegramAllowedChatIDs)
		if strings.TrimSpace(aiCfg.TelegramBotToken) != "" && len(chatIDs) > 0 {
			view.AIOpsTelegramReady = true
			view.EffectiveTelegramHint = fmt.Sprintf("已检测到 AI 运维助手的 Telegram Bot（目标 Chat ID: %s），可直接一键复用", strings.TrimSpace(aiCfg.TelegramAllowedChatIDs))
		}
	}
	if !view.AIOpsTelegramReady {
		view.EffectiveTelegramHint = "AI 运维助手尚未配置 Telegram Bot，如需启用 TG 提醒请取消复用并在下方填写独立的 Bot Token 与 Chat ID"
	}

	previews, tracked, untracked, windowEntries, urgentCount := CollectExpiryOverview(cfg, now)
	view.Servers = previews
	view.TrackedCount = tracked
	view.UntrackedCount = untracked
	view.WindowCount = len(windowEntries)
	view.UrgentCount = urgentCount
	view.WindowCostSummary = summarizeRenewalCosts(windowEntries)

	if DB != nil {
		var logs []model.ExpiryNotifyLog
		_ = DB.Order("id desc").Limit(20).Find(&logs).Error
		view.Logs = logs
	}
	if view.Logs == nil {
		view.Logs = []model.ExpiryNotifyLog{}
	}
	return view
}

// ParseBillingExpiryDetail parses Nezha public_note billingDataMod & planDataMod.extra and returns
// remaining days until expiry in now.Location() (fixing UTC->local date off-by-one shifts).
func ParseBillingExpiryDetail(publicNote string, now time.Time) (remainDays int, expiryDate time.Time, amount string, cycle string, vendor string, autoRenewal bool, ok bool) {
	trimmed := strings.TrimSpace(publicNote)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return 0, time.Time{}, "", "", "", false, false
	}
	var env publicNoteEnvelope
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil || env.BillingDataMod == nil {
		return 0, time.Time{}, "", "", "", false, false
	}
	if env.PlanDataMod != nil {
		vendor = strings.TrimSpace(env.PlanDataMod.Extra)
	}
	b := env.BillingDataMod
	endRaw := strings.TrimSpace(b.EndDate)
	if endRaw == "" || strings.HasPrefix(endRaw, "0000-00-00") {
		return 0, time.Time{}, "", "", vendor, false, false
	}
	cycleRaw := strings.TrimSpace(b.Cycle)
	if cycleRaw == "-" || strings.Contains(strings.ToLower(cycleRaw), "一次性") || strings.Contains(strings.ToLower(cycleRaw), "one") {
		return 0, time.Time{}, "", "", vendor, false, false
	}

	loc := now.Location()
	endTime, parsed := parseFlexibleDate(endRaw, loc)
	if !parsed {
		return 0, time.Time{}, "", "", vendor, false, false
	}
	// CRITICAL: Convert RFC3339 UTC timestamps (e.g. "2026-12-21T16:00:00.000Z") into the panel's local timezone
	// ("2026-12-22 00:00:00 +08:00") BEFORE extracting calendar YYYY-MM-DD!
	endTime = endTime.In(loc)

	autoRen := strings.TrimSpace(b.AutoRenewal) == "1"
	if autoRen && !endTime.After(now) {
		endTime = advanceBillingCycle(endTime, cycleRaw, now)
	}

	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	endDayStart := time.Date(endTime.Year(), endTime.Month(), endTime.Day(), 0, 0, 0, 0, loc)
	days := int(math.Round(endDayStart.Sub(todayStart).Hours() / 24.0))
	return days, endDayStart, strings.TrimSpace(b.Amount), cycleRaw, vendor, autoRen, true
}

// ParseBillingExpiryDays preserves the existing exported signature for compatibility and tests.
func ParseBillingExpiryDays(publicNote string, now time.Time) (remainDays int, expiryDate time.Time, amount string, cycle string, autoRenewal bool, ok bool) {
	days, exp, amt, cyc, _, autoRen, ok := ParseBillingExpiryDetail(publicNote, now)
	return days, exp, amt, cyc, autoRen, ok
}

func parseFlexibleDate(raw string, loc *time.Location) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05-07:00",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
		"2006/01/02",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func advanceBillingCycle(base time.Time, cycleRaw string, now time.Time) time.Time {
	lower := strings.ToLower(strings.TrimSpace(cycleRaw))
	cur := base
	switch {
	case strings.Contains(lower, "day") || strings.Contains(lower, "天") || strings.Contains(lower, "日"):
		for i := 0; i < 3650 && !cur.After(now); i++ {
			cur = cur.AddDate(0, 0, 1)
		}
		return cur
	case strings.Contains(lower, "week") || strings.Contains(lower, "周"):
		for i := 0; i < 600 && !cur.After(now); i++ {
			cur = cur.AddDate(0, 0, 7)
		}
		return cur
	}
	months := 1
	switch {
	case strings.Contains(lower, "年") || strings.Contains(lower, "year") || strings.Contains(lower, "yr") || strings.Contains(lower, "annual"):
		months = 12
	case strings.Contains(lower, "半年") || strings.Contains(lower, "half") || strings.Contains(lower, "semi"):
		months = 6
	case strings.Contains(lower, "季") || strings.Contains(lower, "quarter"):
		months = 3
	default:
		months = 1
	}
	for i := 0; i < 240 && !cur.After(now); i++ {
		cur = cur.AddDate(0, months, 0)
	}
	return cur
}

func parseAlertDayThresholds(raw string) []int {
	var days []int
	seen := make(map[int]struct{})
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == ' ' || r == '\t' || r == '\n'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < 0 || v > 365 {
			continue
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			days = append(days, v)
		}
	}
	if len(days) == 0 {
		return []int{0, 1, 3, 7}
	}
	sort.Ints(days)
	return days
}

func normalizeAlertDaysString(raw string) string {
	days := parseAlertDayThresholds(raw)
	// Store descending (e.g. "7,3,1,0") for natural reading in UI
	parts := make([]string, len(days))
	for i := range days {
		parts[len(days)-1-i] = strconv.Itoa(days[i])
	}
	return strings.Join(parts, ",")
}

// CollectExpiryOverview computes live preview rows for all servers plus the subset inside the alert window.
func CollectExpiryOverview(cfg model.ExpiryNotifyConfig, now time.Time) (previews []model.ExpiryServerPreview, tracked int, untracked int, windowEntries []ExpiryAlertEntry, urgentCount int) {
	if ServerShared == nil {
		return []model.ExpiryServerPreview{}, 0, 0, nil, 0
	}
	thresholds := parseAlertDayThresholds(cfg.AlertDays)
	thresholdSet := make(map[int]struct{}, len(thresholds))
	maxThreshold := 0
	for _, d := range thresholds {
		thresholdSet[d] = struct{}{}
		if d > maxThreshold {
			maxThreshold = d
		}
	}

	previews = make([]model.ExpiryServerPreview, 0)
	for _, server := range ServerShared.Range {
		if server == nil {
			continue
		}
		days, expDate, amount, cycle, vendor, autoRen, ok := ParseBillingExpiryDetail(server.PublicNote, now)
		if !ok {
			untracked++
			previews = append(previews, model.ExpiryServerPreview{
				ServerID:   server.ID,
				ServerName: server.Name,
				Vendor:     vendor,
				HasBilling: false,
			})
			continue
		}
		tracked++
		skippedReason := ""
		if cfg.SkipAutoRenewal && autoRen {
			skippedReason = "已配置跳过自动续费"
		} else if days < 0 && !cfg.IncludeOverdue {
			skippedReason = "已过期（未勾选包含已过期）"
		}

		inWindow := skippedReason == "" && days <= maxThreshold
		_, exactHit := thresholdSet[days]
		triggerHit := skippedReason == "" && (exactHit || (days == 0) || (days < 0 && cfg.IncludeOverdue))

		if inWindow {
			entry := ExpiryAlertEntry{
				ServerID:      server.ID,
				ServerName:    server.Name,
				Vendor:        vendor,
				RemainDays:    days,
				ExpiryDateStr: expDate.Format("2006-01-02"),
				Amount:        amount,
				Cycle:         cycle,
				AutoRenewal:   autoRen,
				TriggerHit:    triggerHit,
			}
			windowEntries = append(windowEntries, entry)
			if days <= 3 {
				urgentCount++
			}
		}

		previews = append(previews, model.ExpiryServerPreview{
			ServerID:      server.ID,
			ServerName:    server.Name,
			Vendor:        vendor,
			HasBilling:    true,
			RemainDays:    days,
			ExpiryDateStr: expDate.Format("2006-01-02"),
			Amount:        amount,
			Cycle:         cycle,
			AutoRenewal:   autoRen,
			InWindow:      inWindow,
			TriggerHit:    triggerHit,
			SkippedReason: skippedReason,
		})
	}

	sort.Slice(previews, func(i, j int) bool {
		if previews[i].HasBilling != previews[j].HasBilling {
			return previews[i].HasBilling
		}
		if previews[i].HasBilling && previews[i].RemainDays != previews[j].RemainDays {
			return previews[i].RemainDays < previews[j].RemainDays
		}
		return previews[i].ServerID < previews[j].ServerID
	})
	sort.Slice(windowEntries, func(i, j int) bool {
		if windowEntries[i].RemainDays != windowEntries[j].RemainDays {
			return windowEntries[i].RemainDays < windowEntries[j].RemainDays
		}
		return windowEntries[i].ServerID < windowEntries[j].ServerID
	})
	return previews, tracked, untracked, windowEntries, urgentCount
}

// SelectExpiryEntriesForMode applies the user's aggregation mode (node_window / daily_digest / node_exact).
func SelectExpiryEntriesForMode(cfg model.ExpiryNotifyConfig, windowEntries []ExpiryAlertEntry, forceAllInWindow bool) []ExpiryAlertEntry {
	if len(windowEntries) == 0 {
		return nil
	}
	if forceAllInWindow {
		return windowEntries
	}
	switch cfg.TriggerMode {
	case model.ExpiryTriggerDailyDigest:
		return windowEntries
	case model.ExpiryTriggerNodeExact:
		var exact []ExpiryAlertEntry
		for _, e := range windowEntries {
			if e.TriggerHit {
				exact = append(exact, e)
			}
		}
		return exact
	default: // model.ExpiryTriggerNodeWindow: if ANY server hits a threshold day, aggregate ALL in-window servers!
		anyHit := false
		for _, e := range windowEntries {
			if e.TriggerHit {
				anyHit = true
				break
			}
		}
		if !anyHit {
			return nil
		}
		return windowEntries
	}
}

// CollectExpiringServers keeps backward compatibility with existing callers/tests.
func CollectExpiringServers(alertDaysRaw string, now time.Time, includeWithinMax bool) []ExpiryAlertEntry {
	cfg := defaultExpiryNotifyConfig()
	cfg.AlertDays = alertDaysRaw
	cfg.IncludeOverdue = true
	_, _, _, windowEntries, _ := CollectExpiryOverview(cfg, now)
	if includeWithinMax {
		return windowEntries
	}
	cfg.TriggerMode = model.ExpiryTriggerNodeExact
	return SelectExpiryEntriesForMode(cfg, windowEntries, false)
}

var amountNumberRegex = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)`)

func summarizeRenewalCosts(entries []ExpiryAlertEntry) string {
	totals := make(map[string]float64)
	order := []string{"¥", "$", "€", "£", "HK$"}
	for _, e := range entries {
		raw := strings.TrimSpace(e.Amount)
		if raw == "" {
			continue
		}
		m := amountNumberRegex.FindStringSubmatch(raw)
		if len(m) < 2 {
			continue
		}
		val, err := strconv.ParseFloat(m[1], 64)
		if err != nil || val <= 0 {
			continue
		}
		upper := strings.ToUpper(raw)
		cur := "¥"
		switch {
		case strings.Contains(upper, "HK$") || strings.Contains(upper, "HKD"):
			cur = "HK$"
		case strings.Contains(raw, "$") || strings.Contains(upper, "USD"):
			cur = "$"
		case strings.Contains(raw, "€") || strings.Contains(upper, "EUR"):
			cur = "€"
		case strings.Contains(raw, "£") || strings.Contains(upper, "GBP"):
			cur = "£"
		case strings.Contains(raw, "¥") || strings.Contains(raw, "￥") || strings.Contains(upper, "CNY") || strings.Contains(upper, "RMB"):
			cur = "¥"
		}
		totals[cur] += val
	}
	if len(totals) == 0 {
		return ""
	}
	var parts []string
	for _, cur := range order {
		if v, ok := totals[cur]; ok && v > 0 {
			parts = append(parts, fmt.Sprintf("%s%.2f", cur, v))
		}
	}
	return strings.Join(parts, " + ")
}

func formatRemainBadgeText(days int) string {
	switch {
	case days < 0:
		return fmt.Sprintf("已过期 %d 天", -days)
	case days == 0:
		return "今天到期"
	case days == 1:
		return "明天到期 (1天)"
	default:
		return fmt.Sprintf("剩余 %d 天", days)
	}
}

func sanitizeMailHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}

func parseEmailRecipients(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t' || r == '，'
	}) {
		p := sanitizeMailHeader(part)
		if p == "" {
			continue
		}
		addr, err := mail.ParseAddress(p)
		if err != nil || addr.Address == "" {
			continue
		}
		low := strings.ToLower(addr.Address)
		if _, ok := seen[low]; !ok {
			seen[low] = struct{}{}
			out = append(out, addr.Address)
		}
	}
	return out
}

func buildAggregatedExpiryMessages(siteName string, cfg model.ExpiryNotifyConfig, entries []ExpiryAlertEntry, now time.Time, isTest bool) (subject string, plainText string, htmlBody string, tgHTML string) {
	if strings.TrimSpace(siteName) == "" {
		siteName = "Nezha Monitoring"
	}
	prefix := strings.TrimSpace(cfg.EmailSubjectPrefix)
	if prefix == "" {
		prefix = fmt.Sprintf("[%s]", siteName)
	}
	costSummary := summarizeRenewalCosts(entries)

	if len(entries) == 0 {
		subject = sanitizeMailHeader(fmt.Sprintf("%s 服务器到期提醒通道测试（当前无临期机器）", prefix))
		plainText = fmt.Sprintf("%s 服务器到期提醒测试\n发送时间：%s\n当前预警阈值（%s 天）内暂无即将到期的服务器，提醒通道配置正常！",
			siteName, now.Format("2006-01-02 15:04"), cfg.AlertDays)
		htmlBody = fmt.Sprintf(`<!doctype html><html><body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#f4f5f7;padding:24px;color:#18181b;">
<div style="max-width:640px;margin:0 auto;background:#ffffff;border-radius:12px;border:1px solid #e4e4e7;overflow:hidden;">
  <div style="background:#0f172a;color:#ffffff;padding:20px 24px;">
    <div style="font-size:18px;font-weight:700;">📅 %s · 到期提醒通道测试成功</div>
    <div style="font-size:13px;color:#94a3b8;margin-top:4px;">时间：%s</div>
  </div>
  <div style="padding:24px;font-size:14px;line-height:1.7;">
    <p style="margin:0 0 12px;">SMTP 聚合邮件通道已打通！当前预警窗口（<strong>%s 天</strong>）内暂无即将到期的服务器。</p>
    <p style="margin:0;color:#64748b;font-size:13px;">当有多台服务器进入临期窗口时，系统会自动将它们聚合成同一封表格邮件发给你，绝不刷屏。</p>
  </div>
</div></body></html>`,
			html.EscapeString(siteName), html.EscapeString(now.Format("2006-01-02 15:04")), html.EscapeString(cfg.AlertDays))
		tgHTML = fmt.Sprintf("📅 <b>%s · 服务器到期提醒测试</b>\n时间：%s\n当前预警窗口（<code>%s</code> 天）内暂无即将到期的服务器，Telegram 聚合提醒通道正常！",
			html.EscapeString(siteName), html.EscapeString(now.Format("2006-01-02 15:04")), html.EscapeString(cfg.AlertDays))
		return subject, plainText, htmlBody, tgHTML
	}

	urgentCount := 0
	expiredCount := 0
	for _, e := range entries {
		if e.RemainDays < 0 {
			expiredCount++
		} else if e.RemainDays <= 3 {
			urgentCount++
		}
	}

	testTag := ""
	if isTest {
		testTag = " [测试]"
	}
	subject = sanitizeMailHeader(fmt.Sprintf("%s%s 服务器即将到期聚合提醒（共 %d 台）", prefix, testTag, len(entries)))

	// 1. Plain-text version
	var pb strings.Builder
	pb.WriteString(fmt.Sprintf("%s%s 服务器到期聚合提醒（共 %d 台）\n", siteName, testTag, len(entries)))
	pb.WriteString(fmt.Sprintf("统计时间：%s | 预警节点：%s 天\n", now.Format("2006-01-02 15:04"), cfg.AlertDays))
	if costSummary != "" {
		pb.WriteString(fmt.Sprintf("本次预计续费汇总：%s\n", costSummary))
	}
	pb.WriteString("\n")
	for i, item := range entries {
		vendorPart := ""
		if item.Vendor != "" {
			vendorPart = " (" + item.Vendor + ")"
		}
		pricePart := ""
		if item.Amount != "" {
			pricePart = " | " + item.Amount
			if item.Cycle != "" {
				pricePart += "/" + item.Cycle
			}
		}
		autoPart := ""
		if item.AutoRenewal {
			autoPart = " [循环周期]"
		}
		pb.WriteString(fmt.Sprintf("%d. %s%s — %s | 到期日 %s%s%s\n",
			i+1, item.ServerName, vendorPart, formatRemainBadgeText(item.RemainDays), item.ExpiryDateStr, pricePart, autoPart))
	}
	plainText = strings.TrimSpace(pb.String())

	// 2. HTML Digest Email (single aggregated email for all upcoming servers!)
	var rowsHTML strings.Builder
	for _, item := range entries {
		badgeBg, badgeColor := "#fef9c3", "#854d0e"
		if item.RemainDays < 0 {
			badgeBg, badgeColor = "#fee2e2", "#991b1b"
		} else if item.RemainDays <= 1 {
			badgeBg, badgeColor = "#fee2e2", "#b91c1c"
		} else if item.RemainDays <= 3 {
			badgeBg, badgeColor = "#ffedd5", "#9a3412"
		}
		vendorCell := "-"
		if item.Vendor != "" {
			vendorCell = html.EscapeString(item.Vendor)
		}
		priceCell := "-"
		if item.Amount != "" {
			priceCell = html.EscapeString(item.Amount)
			if item.Cycle != "" {
				priceCell += `<span style="color:#64748b;font-size:12px;"> / ` + html.EscapeString(item.Cycle) + `</span>`
			}
		}
		tagCell := ""
		if item.TriggerHit {
			tagCell += `<span style="display:inline-block;background:#dbeafe;color:#1d4ed8;padding:1px 6px;border-radius:4px;font-size:11px;margin-right:4px;">命中节点</span>`
		}
		if item.AutoRenewal {
			tagCell += `<span style="display:inline-block;background:#f1f5f9;color:#475569;padding:1px 6px;border-radius:4px;font-size:11px;">循环周期</span>`
		}
		if tagCell == "" {
			tagCell = `<span style="color:#94a3b8;font-size:12px;">常规</span>`
		}

		rowsHTML.WriteString(fmt.Sprintf(`<tr>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;font-weight:600;color:#0f172a;">%s</td>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;color:#475569;font-size:13px;">%s</td>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;white-space:nowrap;font-family:monospace;font-size:13px;">%s</td>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;white-space:nowrap;"><span style="display:inline-block;background:%s;color:%s;padding:2px 8px;border-radius:999px;font-size:12px;font-weight:600;">%s</span></td>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;white-space:nowrap;font-size:13px;">%s</td>
  <td style="padding:10px 12px;border-bottom:1px solid #e4e4e7;white-space:nowrap;">%s</td>
</tr>`,
			html.EscapeString(item.ServerName),
			vendorCell,
			html.EscapeString(item.ExpiryDateStr),
			badgeBg, badgeColor, html.EscapeString(formatRemainBadgeText(item.RemainDays)),
			priceCell,
			tagCell,
		))
	}

	costPill := ""
	if costSummary != "" {
		costPill = fmt.Sprintf(`<span style="display:inline-block;background:#ecfdf5;color:#047857;padding:4px 10px;border-radius:999px;font-size:12px;font-weight:600;margin-right:8px;">💰 预计续费：%s</span>`, html.EscapeString(costSummary))
	}
	urgentPill := ""
	if urgentCount+expiredCount > 0 {
		urgentPill = fmt.Sprintf(`<span style="display:inline-block;background:#fee2e2;color:#b91c1c;padding:4px 10px;border-radius:999px;font-size:12px;font-weight:600;margin-right:8px;">🔥 紧急（≤3天/过期）：%d 台</span>`, urgentCount+expiredCount)
	}

	htmlBody = fmt.Sprintf(`<!doctype html><html><body style="margin:0;padding:24px;background:#f4f5f7;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'PingFang SC','Microsoft YaHei',sans-serif;color:#18181b;">
<div style="max-width:760px;margin:0 auto;background:#ffffff;border-radius:12px;border:1px solid #e4e4e7;overflow:hidden;">
  <div style="background:#0f172a;color:#ffffff;padding:20px 24px;">
    <div style="font-size:18px;font-weight:700;">📅 %s%s · 服务器到期聚合提醒</div>
    <div style="font-size:13px;color:#94a3b8;margin-top:4px;">本次汇总 <strong>%d</strong> 台临期服务器 · 统计时间 %s</div>
  </div>
  <div style="padding:16px 24px 8px;">
    %s%s<span style="display:inline-block;background:#f1f5f9;color:#334155;padding:4px 10px;border-radius:999px;font-size:12px;">预警节点：%s 天</span>
  </div>
  <div style="padding:12px 24px 24px;overflow-x:auto;">
    <table style="width:100%%;border-collapse:collapse;font-size:14px;text-align:left;">
      <thead>
        <tr style="background:#f8fafc;color:#475569;font-size:12px;text-transform:uppercase;">
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">服务器名称</th>
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">商家</th>
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">到期日</th>
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">剩余天数</th>
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">续费金额</th>
          <th style="padding:10px 12px;border-bottom:2px solid #e2e8f0;">标签</th>
        </tr>
      </thead>
      <tbody>%s</tbody>
    </table>
    <p style="margin:16px 0 0;font-size:12px;color:#64748b;">本邮件由哪吒探针「到期提醒中心」自动聚合发送。多台临期服务器已合并至同一封邮件，如需调整提前天数或发送时间请前往后台「📅 到期提醒」。</p>
  </div>
</div></body></html>`,
		html.EscapeString(siteName), html.EscapeString(testTag), len(entries), html.EscapeString(now.Format("2006-01-02 15:04")),
		urgentPill, costPill, html.EscapeString(cfg.AlertDays), rowsHTML.String())

	// 3. Telegram HTML aggregated card
	var tb strings.Builder
	tb.WriteString(fmt.Sprintf("📅 <b>%s%s · 服务器到期聚合提醒（共 %d 台）</b>\n", html.EscapeString(siteName), html.EscapeString(testTag), len(entries)))
	if costSummary != "" {
		tb.WriteString(fmt.Sprintf("💰 预计续费汇总：<b>%s</b>\n", html.EscapeString(costSummary)))
	}
	tb.WriteString(fmt.Sprintf("🕒 统计时间：%s\n\n", html.EscapeString(now.Format("2006-01-02 15:04"))))
	for _, item := range entries {
		icon := "🟡"
		if item.RemainDays <= 1 {
			icon = "🔴"
		} else if item.RemainDays <= 3 {
			icon = "🟠"
		}
		meta := []string{item.ExpiryDateStr}
		if item.Vendor != "" {
			meta = append(meta, item.Vendor)
		}
		if item.Amount != "" {
			p := item.Amount
			if item.Cycle != "" {
				p += "/" + item.Cycle
			}
			meta = append(meta, p)
		}
		tb.WriteString(fmt.Sprintf("%s <b>%s</b> — <b>%s</b>\n    <code>%s</code>\n",
			icon,
			html.EscapeString(item.ServerName),
			html.EscapeString(formatRemainBadgeText(item.RemainDays)),
			html.EscapeString(strings.Join(meta, " · ")),
		))
	}
	tgHTML = strings.TrimSpace(tb.String())
	return subject, plainText, htmlBody, tgHTML
}

// smtpLoginAuth implements the SMTP LOGIN mechanism for servers that do not advertise PLAIN.
type smtpLoginAuth struct {
	username, password string
}

func (a *smtpLoginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", []byte{}, nil
}

func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	if strings.Contains(prompt, "username") {
		return []byte(a.username), nil
	}
	if strings.Contains(prompt, "password") {
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected SMTP LOGIN challenge: %q", string(fromServer))
}

func encodeBase64Lines(s string) string {
	enc := base64.StdEncoding.EncodeToString([]byte(s))
	var sb strings.Builder
	for len(enc) > 76 {
		sb.WriteString(enc[:76])
		sb.WriteString("\r\n")
		enc = enc[76:]
	}
	if len(enc) > 0 {
		sb.WriteString(enc)
		sb.WriteString("\r\n")
	}
	return sb.String()
}

func buildMIMEMultipartEmail(fromName, fromAddr string, toAddrs []string, subject, plainText, htmlBody string) []byte {
	randBuf := make([]byte, 12)
	_, _ = rand.Read(randBuf)
	boundary := "nz-expiry-" + hex.EncodeToString(randBuf)

	fromHeader := fromAddr
	if cleanName := sanitizeMailHeader(fromName); cleanName != "" {
		fromHeader = fmt.Sprintf("%s <%s>", mime.BEncoding.Encode("utf-8", cleanName), fromAddr)
	}
	encodedSubject := mime.BEncoding.Encode("utf-8", sanitizeMailHeader(subject))

	var msg bytes.Buffer
	msg.WriteString("From: " + fromHeader + "\r\n")
	msg.WriteString("To: " + strings.Join(toAddrs, ", ") + "\r\n")
	msg.WriteString("Subject: " + encodedSubject + "\r\n")
	msg.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	msg.WriteString(fmt.Sprintf("Message-ID: <%s@nezha-expiry>\r\n", hex.EncodeToString(randBuf)))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString(fmt.Sprintf("Content-Type: multipart/alternative; boundary=%q\r\n", boundary))
	msg.WriteString("\r\n")

	msg.WriteString("--" + boundary + "\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	msg.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	msg.WriteString(encodeBase64Lines(plainText))

	msg.WriteString("--" + boundary + "\r\n")
	msg.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	msg.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	msg.WriteString(encodeBase64Lines(htmlBody))

	msg.WriteString("--" + boundary + "--\r\n")
	return msg.Bytes()
}

// sendSMTPEmail sends one multipart (plain + HTML) email using pure Go stdlib net/smtp + crypto/tls.
func sendSMTPEmail(ctx context.Context, cfg model.ExpiryNotifyConfig, siteName, subject, plainText, htmlBody string) error {
	host := strings.TrimSpace(cfg.SMTPHost)
	if host == "" {
		return errors.New("请填写 SMTP 服务器地址")
	}
	port := cfg.SMTPPort
	if port <= 0 || port > 65535 {
		port = 465
	}
	recipients := parseEmailRecipients(cfg.EmailTo)
	if len(recipients) == 0 {
		return errors.New("请填写至少一个有效的收件人邮箱")
	}
	fromAddr := sanitizeMailHeader(cfg.EmailFrom)
	if fromAddr == "" {
		fromAddr = sanitizeMailHeader(cfg.SMTPUsername)
	}
	parsedFrom, err := mail.ParseAddress(fromAddr)
	if err != nil || parsedFrom.Address == "" {
		return errors.New("发件人邮箱格式无效（留空时需保证 SMTP 用户名是合法邮箱地址）")
	}
	fromName := strings.TrimSpace(cfg.EmailFromName)
	if fromName == "" {
		fromName = siteName
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if cfg.SMTPEncryption == model.SMTPEncryptionSSL {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器 %s 失败: %w", addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("初始化 SMTP 会话失败: %w", err)
	}
	defer func() {
		_ = client.Quit()
		_ = conn.Close()
	}()

	if cfg.SMTPEncryption == model.SMTPEncryptionSTARTTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return fmt.Errorf("SMTP STARTTLS 握手失败: %w", err)
			}
		} else {
			return errors.New("SMTP 服务器不支持 STARTTLS，请检查端口或加密方式（465 通常选 SSL/TLS）")
		}
	} else if cfg.SMTPEncryption == model.SMTPEncryptionNone {
		if ok, _ := client.Extension("STARTTLS"); ok {
			_ = client.StartTLS(tlsCfg)
		}
	}

	if strings.TrimSpace(cfg.SMTPUsername) != "" {
		okAuth, authMechs := client.Extension("AUTH")
		if okAuth {
			var auth smtp.Auth
			if strings.Contains(strings.ToUpper(authMechs), "PLAIN") {
				auth = smtp.PlainAuth("", cfg.SMTPUsername, cfg.SMTPPassword, host)
			} else {
				auth = &smtpLoginAuth{username: cfg.SMTPUsername, password: cfg.SMTPPassword}
			}
			if err := client.Auth(auth); err != nil {
				// Retry with LOGIN if PLAIN failed on quirky mail servers
				if strings.Contains(strings.ToUpper(authMechs), "LOGIN") {
					if err2 := client.Auth(&smtpLoginAuth{username: cfg.SMTPUsername, password: cfg.SMTPPassword}); err2 != nil {
						return fmt.Errorf("SMTP 认证失败: %w", err)
					}
				} else {
					return fmt.Errorf("SMTP 认证失败: %w", err)
				}
			}
		}
	}

	if err := client.Mail(parsedFrom.Address); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 失败: %w", err)
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("SMTP RCPT TO (%s) 失败: %w", rcpt, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 失败: %w", err)
	}
	rawMsg := buildMIMEMultipartEmail(fromName, parsedFrom.Address, recipients, subject, plainText, htmlBody)
	if _, err := w.Write(rawMsg); err != nil {
		return fmt.Errorf("写入邮件正文失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("提交邮件失败: %w", err)
	}
	return nil
}

func resolveEffectiveTelegram(cfg model.ExpiryNotifyConfig) (endpoint, token string, chatIDs []int64, err error) {
	if cfg.UseAIOpsTelegram {
		if AIOpsShared == nil {
			return "", "", nil, errors.New("AI 运维模块尚未初始化，无法复用 Telegram Bot")
		}
		aiCfg := AIOpsShared.GetConfigSnapshot()
		token = strings.TrimSpace(aiCfg.TelegramBotToken)
		endpoint = strings.TrimRight(strings.TrimSpace(aiCfg.TelegramEndpoint), "/")
		idsMap := parseAllowedTelegramIDs(aiCfg.TelegramAllowedChatIDs)
		for id := range idsMap {
			chatIDs = append(chatIDs, id)
		}
		if token == "" || len(chatIDs) == 0 {
			return "", "", nil, errors.New("AI 运维助手尚未配置 Telegram Bot Token 或 Chat ID，请先在 AI 运维配置或取消勾选「复用」后单独填写")
		}
	} else {
		token = strings.TrimSpace(cfg.TelegramBotToken)
		endpoint = strings.TrimRight(strings.TrimSpace(cfg.TelegramEndpoint), "/")
		idsMap := parseAllowedTelegramIDs(cfg.TelegramChatIDs)
		for id := range idsMap {
			chatIDs = append(chatIDs, id)
		}
		if token == "" {
			return "", "", nil, errors.New("请填写 Telegram Bot Token")
		}
		if len(chatIDs) == 0 {
			return "", "", nil, errors.New("请填写至少一个有效的数字 Telegram Chat ID")
		}
	}
	if endpoint == "" {
		endpoint = "https://api.telegram.org"
	}
	sort.Slice(chatIDs, func(i, j int) bool { return chatIDs[i] < chatIDs[j] })
	return endpoint, token, chatIDs, nil
}

func sendTelegramHTMLStrict(ctx context.Context, cfg model.ExpiryNotifyConfig, htmlText string) error {
	endpoint, token, chatIDs, err := resolveEffectiveTelegram(cfg)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	chunks := splitRunes(htmlText, 3800)

	var errs []string
	for _, chatID := range chatIDs {
		for _, chunk := range chunks {
			payload, _ := json.Marshal(map[string]any{
				"chat_id":                  chatID,
				"text":                     chunk,
				"parse_mode":               "HTML",
				"disable_web_page_preview": true,
			})
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/bot%s/sendMessage", endpoint, token), bytes.NewReader(payload))
			if reqErr != nil {
				errs = append(errs, reqErr.Error())
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := client.Do(req)
			if doErr != nil {
				errs = append(errs, fmt.Sprintf("Chat %d: %v", chatID, doErr))
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			var apiResp struct {
				OK          bool   `json:"ok"`
				Description string `json:"description"`
			}
			if resp.StatusCode >= 300 || json.Unmarshal(body, &apiResp) != nil || !apiResp.OK {
				desc := strings.TrimSpace(apiResp.Description)
				if desc == "" {
					desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
				}
				errs = append(errs, fmt.Sprintf("Chat %d: %s", chatID, desc))
			}
		}
	}
	if len(errs) > 0 {
		return errors.New("Telegram 发送失败: " + strings.Join(errs, "; "))
	}
	return nil
}

func (en *ExpiryNotifyClass) recordLog(source string, matched int, channels []string, status, summary, detail string) {
	if DB == nil {
		return
	}
	row := model.ExpiryNotifyLog{
		TriggerSource: source,
		MatchedCount:  matched,
		Channels:      strings.Join(channels, ","),
		Status:        status,
		Summary:       summary,
		Detail:        detail,
	}
	_ = DB.Create(&row).Error
	var oldIDs []uint64
	DB.Model(&model.ExpiryNotifyLog{}).Order("id desc").Offset(30).Pluck("id", &oldIDs)
	if len(oldIDs) > 0 {
		DB.Where("id IN ?", oldIDs).Delete(&model.ExpiryNotifyLog{})
	}
}

func (en *ExpiryNotifyClass) saveLastSent(status, summary string, count int, scheduledDate string) {
	now := time.Now()
	en.mu.Lock()
	en.cfg.LastSentAt = &now
	en.cfg.LastSentStatus = status
	en.cfg.LastSentSummary = summary
	en.cfg.LastSentCount = count
	if scheduledDate != "" {
		en.cfg.LastScheduledDate = scheduledDate
	}
	snapshot := en.cfg
	en.mu.Unlock()
	if DB != nil {
		_ = DB.Save(&snapshot).Error
	}
}

// TestEmailChannel tests SMTP connectivity and sends a real aggregated preview email using form overrides or saved config.
func (en *ExpiryNotifyClass) TestEmailChannel(ctx context.Context, form *model.ExpiryNotifyConfigUpdateForm) (int, string, error) {
	cfg := en.GetConfigSnapshot()
	if form != nil {
		cfg = en.applyFormToConfig(cfg, *form)
	}
	loc := currentLocation()
	now := time.Now().In(loc)
	siteName := "Nezha Monitoring"
	if Conf != nil && strings.TrimSpace(Conf.SiteName) != "" {
		siteName = strings.TrimSpace(Conf.SiteName)
	}
	_, _, _, windowEntries, _ := CollectExpiryOverview(cfg, now)
	subject, plain, htmlBody, _ := buildAggregatedExpiryMessages(siteName, cfg, windowEntries, now, true)

	sendCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := sendSMTPEmail(sendCtx, cfg, siteName, subject, plain, htmlBody); err != nil {
		en.recordLog("test_email", len(windowEntries), []string{"email"}, "error", "测试邮件发送失败", err.Error())
		return len(windowEntries), "", err
	}
	msg := fmt.Sprintf("测试邮件已发送至 %s（聚合了 %d 台临期服务器）", strings.Join(parseEmailRecipients(cfg.EmailTo), ", "), len(windowEntries))
	en.recordLog("test_email", len(windowEntries), []string{"email"}, "ok", msg, plain)
	return len(windowEntries), msg, nil
}

// TestTelegramChannel tests Telegram Bot delivery using form overrides (or AI Ops Bot reuse).
func (en *ExpiryNotifyClass) TestTelegramChannel(ctx context.Context, form *model.ExpiryNotifyConfigUpdateForm) (int, string, error) {
	cfg := en.GetConfigSnapshot()
	if form != nil {
		cfg = en.applyFormToConfig(cfg, *form)
	}
	loc := currentLocation()
	now := time.Now().In(loc)
	siteName := "Nezha Monitoring"
	if Conf != nil && strings.TrimSpace(Conf.SiteName) != "" {
		siteName = strings.TrimSpace(Conf.SiteName)
	}
	_, _, _, windowEntries, _ := CollectExpiryOverview(cfg, now)
	_, plain, _, tgHTML := buildAggregatedExpiryMessages(siteName, cfg, windowEntries, now, true)

	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sendTelegramHTMLStrict(sendCtx, cfg, tgHTML); err != nil {
		en.recordLog("test_telegram", len(windowEntries), []string{"telegram"}, "error", "测试 Telegram 推送失败", err.Error())
		return len(windowEntries), "", err
	}
	msg := fmt.Sprintf("测试 Telegram 提醒已发送（聚合了 %d 台临期服务器）", len(windowEntries))
	en.recordLog("test_telegram", len(windowEntries), []string{"telegram"}, "ok", msg, plain)
	return len(windowEntries), msg, nil
}

// DispatchAggregatedReminder executes one aggregated expiry reminder across all enabled channels.
func (en *ExpiryNotifyClass) DispatchAggregatedReminder(ctx context.Context, source string, forceAllInWindow bool, scheduledDate string) (int, string, error) {
	cfg := en.GetConfigSnapshot()
	loc := currentLocation()
	now := time.Now().In(loc)
	siteName := "Nezha Monitoring"
	if Conf != nil && strings.TrimSpace(Conf.SiteName) != "" {
		siteName = strings.TrimSpace(Conf.SiteName)
	}

	_, _, _, windowEntries, _ := CollectExpiryOverview(cfg, now)
	entries := SelectExpiryEntriesForMode(cfg, windowEntries, forceAllInWindow)
	if len(entries) == 0 && !forceAllInWindow {
		return 0, "", nil
	}

	if !cfg.EmailEnabled && !cfg.TelegramEnabled && cfg.NotificationGroupID == 0 {
		err := errors.New("请至少开启「邮箱提醒」或「Telegram 提醒」（或选择通知组）后再发送")
		if forceAllInWindow {
			return 0, "", err
		}
		return 0, "", nil
	}

	subject, plain, htmlBody, tgHTML := buildAggregatedExpiryMessages(siteName, cfg, entries, now, false)

	var okChannels []string
	var errMsgs []string
	var triedChannels []string

	if cfg.EmailEnabled {
		triedChannels = append(triedChannels, "email")
		sendCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		err := sendSMTPEmail(sendCtx, cfg, siteName, subject, plain, htmlBody)
		cancel()
		if err != nil {
			errMsgs = append(errMsgs, "邮箱: "+err.Error())
		} else {
			okChannels = append(okChannels, "邮箱")
		}
	}

	if cfg.TelegramEnabled {
		triedChannels = append(triedChannels, "telegram")
		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := sendTelegramHTMLStrict(sendCtx, cfg, tgHTML)
		cancel()
		if err != nil {
			errMsgs = append(errMsgs, "Telegram: "+err.Error())
		} else {
			okChannels = append(okChannels, "Telegram")
		}
	}

	if cfg.NotificationGroupID > 0 && NotificationShared != nil {
		triedChannels = append(triedChannels, "webhook")
		NotificationShared.SendNotification(cfg.NotificationGroupID, plain, "")
		okChannels = append(okChannels, fmt.Sprintf("通知组#%d", cfg.NotificationGroupID))
	}

	status := "ok"
	var summary string
	if len(errMsgs) > 0 && len(okChannels) == 0 {
		status = "error"
		summary = fmt.Sprintf("推送失败（%d 台临期）：%s", len(entries), strings.Join(errMsgs, "；"))
	} else if len(errMsgs) > 0 {
		status = "partial"
		summary = fmt.Sprintf("部分通道成功（成功：%s；失败：%s；共 %d 台）", strings.Join(okChannels, "+"), strings.Join(errMsgs, "；"), len(entries))
	} else {
		summary = fmt.Sprintf("已通过 %s 聚合提醒 %d 台临期服务器", strings.Join(okChannels, " + "), len(entries))
	}

	en.saveLastSent(status, summary, len(entries), scheduledDate)
	en.recordLog(source, len(entries), triedChannels, status, summary, plain)
	log.Printf("NEZHA>> ExpiryNotify [%s] status=%s matched=%d channels=%v", source, status, len(entries), triedChannels)

	if status == "error" {
		return len(entries), summary, errors.New(summary)
	}
	return len(entries), summary, nil
}

// RunScheduledTick is invoked every 1 minute from cron. Zero noise until scheduled HH:MM is reached once per calendar day.
func (en *ExpiryNotifyClass) RunScheduledTick() {
	if en == nil {
		return
	}
	if !en.runLock.TryLock() {
		return
	}
	defer en.runLock.Unlock()

	cfg := en.GetConfigSnapshot()
	if !cfg.Enabled {
		return
	}
	if !cfg.EmailEnabled && !cfg.TelegramEnabled && cfg.NotificationGroupID == 0 {
		return
	}

	loc := currentLocation()
	now := time.Now().In(loc)
	todayStr := now.Format("2006-01-02")
	if cfg.LastScheduledDate == todayStr {
		return
	}
	scheduledMin := cfg.ScheduleHour*60 + cfg.ScheduleMinute
	curMin := now.Hour()*60 + now.Minute()
	if curMin < scheduledMin || curMin >= scheduledMin+5 {
		return
	}

	// Mark today's scheduled check BEFORE sending so restarts/ticks never double-send.
	en.mu.Lock()
	en.cfg.LastScheduledDate = todayStr
	snap := en.cfg
	en.mu.Unlock()
	if DB != nil {
		_ = DB.Model(&model.ExpiryNotifyConfig{}).Where("id = ?", 1).Update("last_scheduled_date", todayStr).Error
	}
	_ = snap

	_, _, _ = en.DispatchAggregatedReminder(context.Background(), "scheduled", false, todayStr)
}

// CheckAndSendExpiryNotifications keeps compatibility with the legacy /setting/expiry-notify/test endpoint.
func CheckAndSendExpiryNotifications(force bool) (sentCount int, message string, err error) {
	if ExpiryNotifyShared == nil {
		return 0, "", errors.New("expiry notification service unavailable")
	}
	if force {
		return ExpiryNotifyShared.DispatchAggregatedReminder(context.Background(), "manual", true, "")
	}
	ExpiryNotifyShared.RunScheduledTick()
	return 0, "", nil
}

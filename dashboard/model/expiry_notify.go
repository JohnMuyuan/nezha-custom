package model

import (
	"strings"
	"time"
)

const (
	ExpiryTriggerNodeWindow  = "node_window"
	ExpiryTriggerDailyDigest = "daily_digest"
	ExpiryTriggerNodeExact   = "node_exact"

	SMTPEncryptionSSL      = "ssl"
	SMTPEncryptionSTARTTLS = "starttls"
	SMTPEncryptionNone     = "none"
)

// ExpiryNotifyConfig stores the singleton server-expiration reminder configuration in SQLite (ID = 1).
// Secret fields (SMTPPassword, TelegramBotToken) are never serialized to JSON directly.
type ExpiryNotifyConfig struct {
	ID        uint64    `gorm:"primaryKey;autoIncrement:false" json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Enabled         bool   `json:"enabled"`
	TriggerMode     string `json:"trigger_mode"`      // node_window | daily_digest | node_exact
	AlertDays       string `json:"alert_days"`        // e.g. "7,3,1,0"
	ScheduleHour    int    `json:"schedule_hour"`     // 0-23
	ScheduleMinute  int    `json:"schedule_minute"`   // 0-59
	IncludeOverdue  bool   `json:"include_overdue"`   // include expired non-auto-renewal servers
	SkipAutoRenewal bool   `json:"skip_auto_renewal"` // default false (many users mark autoRenewal=1 for cycle rolling)

	// Aggregated SMTP email reminder
	EmailEnabled       bool   `json:"email_enabled"`
	SMTPHost           string `json:"smtp_host"`
	SMTPPort           int    `json:"smtp_port"`
	SMTPEncryption     string `json:"smtp_encryption"` // ssl | starttls | none
	SMTPUsername       string `json:"smtp_username"`
	SMTPPassword       string `json:"-"`
	EmailFrom          string `json:"email_from"`
	EmailFromName      string `json:"email_from_name"`
	EmailTo            string `json:"email_to"`
	EmailSubjectPrefix string `json:"email_subject_prefix"`

	// Aggregated Telegram reminder
	TelegramEnabled  bool   `json:"telegram_enabled"`
	UseAIOpsTelegram bool   `json:"use_ai_ops_telegram"`
	TelegramBotToken string `json:"-"`
	TelegramEndpoint string `json:"telegram_endpoint"`
	TelegramChatIDs  string `json:"telegram_chat_ids"`

	// Optional legacy Nezha notification group forwarding
	NotificationGroupID uint64 `json:"notification_group_id"`

	// Persisted scheduling / audit state
	LastScheduledDate string     `json:"last_scheduled_date"`
	LastSentAt        *time.Time `json:"last_sent_at,omitempty"`
	LastSentStatus    string     `json:"last_sent_status"` // ok | partial | error | ""
	LastSentSummary   string     `json:"last_sent_summary"`
	LastSentCount     int        `json:"last_sent_count"`
}

// ExpiryNotifyLog records recent expiry reminder executions in SQLite.
type ExpiryNotifyLog struct {
	ID            uint64    `gorm:"primaryKey" json:"id"`
	CreatedAt     time.Time `json:"created_at"`
	TriggerSource string    `json:"trigger_source"` // scheduled | manual | test_email | test_telegram
	MatchedCount  int       `json:"matched_count"`
	Channels      string    `json:"channels"` // e.g. "email,telegram"
	Status        string    `json:"status"`   // ok | partial | error
	Summary       string    `json:"summary"`
	Detail        string    `json:"detail"`
}

// ExpiryServerPreview represents one server's computed expiration status for the admin preview board.
type ExpiryServerPreview struct {
	ServerID      uint64 `json:"server_id"`
	ServerName    string `json:"server_name"`
	Vendor        string `json:"vendor,omitempty"`
	HasBilling    bool   `json:"has_billing"`
	RemainDays    int    `json:"remain_days"`
	ExpiryDateStr string `json:"expiry_date_str,omitempty"`
	Amount        string `json:"amount,omitempty"`
	Cycle         string `json:"cycle,omitempty"`
	AutoRenewal   bool   `json:"auto_renewal"`
	InWindow      bool   `json:"in_window"`
	TriggerHit    bool   `json:"trigger_hit"`
	SkippedReason string `json:"skipped_reason,omitempty"`
}

// ExpiryNotifyConfigView is the admin-facing DTO with masked secrets, live previews, and send logs.
type ExpiryNotifyConfigView struct {
	Enabled         bool   `json:"enabled"`
	TriggerMode     string `json:"trigger_mode"`
	AlertDays       string `json:"alert_days"`
	ScheduleHour    int    `json:"schedule_hour"`
	ScheduleMinute  int    `json:"schedule_minute"`
	IncludeOverdue  bool   `json:"include_overdue"`
	SkipAutoRenewal bool   `json:"skip_auto_renewal"`

	EmailEnabled       bool   `json:"email_enabled"`
	SMTPHost           string `json:"smtp_host"`
	SMTPPort           int    `json:"smtp_port"`
	SMTPEncryption     string `json:"smtp_encryption"`
	SMTPUsername       string `json:"smtp_username"`
	SMTPPasswordMasked string `json:"smtp_password_masked"`
	HasSMTPPassword    bool   `json:"has_smtp_password"`
	EmailFrom          string `json:"email_from"`
	EmailFromName      string `json:"email_from_name"`
	EmailTo            string `json:"email_to"`
	EmailSubjectPrefix string `json:"email_subject_prefix"`

	TelegramEnabled        bool   `json:"telegram_enabled"`
	UseAIOpsTelegram       bool   `json:"use_ai_ops_telegram"`
	TelegramBotTokenMasked string `json:"telegram_bot_token_masked"`
	HasTelegramToken       bool   `json:"has_telegram_token"`
	TelegramEndpoint       string `json:"telegram_endpoint"`
	TelegramChatIDs        string `json:"telegram_chat_ids"`

	NotificationGroupID uint64 `json:"notification_group_id"`

	LastScheduledDate string     `json:"last_scheduled_date"`
	LastSentAt        *time.Time `json:"last_sent_at,omitempty"`
	LastSentStatus    string     `json:"last_sent_status"`
	LastSentSummary   string     `json:"last_sent_summary"`
	LastSentCount     int        `json:"last_sent_count"`

	// Live runtime context
	AIOpsTelegramReady    bool                  `json:"ai_ops_telegram_ready"`
	EffectiveTelegramHint string                `json:"effective_telegram_hint"`
	ServerTimezone        string                `json:"server_timezone"`
	SiteName              string                `json:"site_name"`
	TrackedCount          int                   `json:"tracked_count"`
	UntrackedCount        int                   `json:"untracked_count"`
	WindowCount           int                   `json:"window_count"`
	UrgentCount           int                   `json:"urgent_count"`
	WindowCostSummary     string                `json:"window_cost_summary"`
	Servers               []ExpiryServerPreview `json:"servers"`
	Logs                  []ExpiryNotifyLog     `json:"logs"`
}

// ExpiryNotifyConfigUpdateForm accepts updates (and unsaved test overrides) from the Admin UI.
type ExpiryNotifyConfigUpdateForm struct {
	Enabled         bool   `json:"enabled"`
	TriggerMode     string `json:"trigger_mode"`
	AlertDays       string `json:"alert_days"`
	ScheduleHour    int    `json:"schedule_hour"`
	ScheduleMinute  int    `json:"schedule_minute"`
	IncludeOverdue  bool   `json:"include_overdue"`
	SkipAutoRenewal bool   `json:"skip_auto_renewal"`

	EmailEnabled       bool   `json:"email_enabled"`
	SMTPHost           string `json:"smtp_host"`
	SMTPPort           int    `json:"smtp_port"`
	SMTPEncryption     string `json:"smtp_encryption"`
	SMTPUsername       string `json:"smtp_username"`
	SMTPPassword       string `json:"smtp_password"`
	EmailFrom          string `json:"email_from"`
	EmailFromName      string `json:"email_from_name"`
	EmailTo            string `json:"email_to"`
	EmailSubjectPrefix string `json:"email_subject_prefix"`

	TelegramEnabled     bool   `json:"telegram_enabled"`
	UseAIOpsTelegram    bool   `json:"use_ai_ops_telegram"`
	TelegramBotToken    string `json:"telegram_bot_token"`
	TelegramEndpoint    string `json:"telegram_endpoint"`
	TelegramChatIDs     string `json:"telegram_chat_ids"`
	NotificationGroupID uint64 `json:"notification_group_id"`
}

func (c *ExpiryNotifyConfig) ToBaseView() ExpiryNotifyConfigView {
	return ExpiryNotifyConfigView{
		Enabled:                c.Enabled,
		TriggerMode:            c.TriggerMode,
		AlertDays:              c.AlertDays,
		ScheduleHour:           c.ScheduleHour,
		ScheduleMinute:         c.ScheduleMinute,
		IncludeOverdue:         c.IncludeOverdue,
		SkipAutoRenewal:        c.SkipAutoRenewal,
		EmailEnabled:           c.EmailEnabled,
		SMTPHost:               c.SMTPHost,
		SMTPPort:               c.SMTPPort,
		SMTPEncryption:         c.SMTPEncryption,
		SMTPUsername:           c.SMTPUsername,
		SMTPPasswordMasked:     MaskSecret(c.SMTPPassword),
		HasSMTPPassword:        strings.TrimSpace(c.SMTPPassword) != "",
		EmailFrom:              c.EmailFrom,
		EmailFromName:          c.EmailFromName,
		EmailTo:                c.EmailTo,
		EmailSubjectPrefix:     c.EmailSubjectPrefix,
		TelegramEnabled:        c.TelegramEnabled,
		UseAIOpsTelegram:       c.UseAIOpsTelegram,
		TelegramBotTokenMasked: MaskSecret(c.TelegramBotToken),
		HasTelegramToken:       strings.TrimSpace(c.TelegramBotToken) != "",
		TelegramEndpoint:       c.TelegramEndpoint,
		TelegramChatIDs:        c.TelegramChatIDs,
		NotificationGroupID:    c.NotificationGroupID,
		LastScheduledDate:      c.LastScheduledDate,
		LastSentAt:             c.LastSentAt,
		LastSentStatus:         c.LastSentStatus,
		LastSentSummary:        c.LastSentSummary,
		LastSentCount:          c.LastSentCount,
	}
}

package model

import "time"

// HAConf configures high-availability self-health checks, storm circuit
// breaking, one-way primary -> standby config sync, and standby watchdog mode.
type HAConf struct {
	StandbyMode bool `koanf:"standby_mode" json:"standby_mode,omitempty"`

	// --- Primary self-health & storm circuit breaker ---
	DisableSelfCheck       bool     `koanf:"disable_self_check" json:"disable_self_check,omitempty"`
	SelfCheckTargets       []string `koanf:"self_check_targets" json:"self_check_targets,omitempty"`
	StormMinOfflineCount   int      `koanf:"storm_min_offline_count" json:"storm_min_offline_count,omitempty"`
	StormMinOfflinePercent int      `koanf:"storm_min_offline_percent" json:"storm_min_offline_percent,omitempty"`
	StormRecoveryGraceSec  int      `koanf:"storm_recovery_grace_sec" json:"storm_recovery_grace_sec,omitempty"`

	// --- Primary -> Standby one-way hot sync & failover target ---
	StandbySyncURL       string `koanf:"standby_sync_url" json:"standby_sync_url,omitempty"`
	StandbySyncToken     string `koanf:"standby_sync_token" json:"standby_sync_token,omitempty"`
	StandbySyncIntervalM int    `koanf:"standby_sync_interval_min" json:"standby_sync_interval_min,omitempty"`
	StandbyAgentEndpoint string `koanf:"standby_agent_endpoint" json:"standby_agent_endpoint,omitempty"`
	StandbyAgentTLS      bool   `koanf:"standby_agent_tls" json:"standby_agent_tls,omitempty"`
	StandbyAgentInsecure bool   `koanf:"standby_agent_insecure_tls" json:"standby_agent_insecure_tls,omitempty"`

	// --- Standby watchdog & Passkey cross-subdomain RP ID ---
	PrimaryHealthURL        string `koanf:"primary_health_url" json:"primary_health_url,omitempty"`
	PrimaryCheckIntervalSec int    `koanf:"primary_check_interval_sec" json:"primary_check_interval_sec,omitempty"`
	PrimaryFailThreshold    int    `koanf:"primary_fail_threshold" json:"primary_fail_threshold,omitempty"`
	StandbyPublicURL        string `koanf:"standby_public_url" json:"standby_public_url,omitempty"`
	PasskeyRPID             string `koanf:"passkey_rp_id" json:"passkey_rp_id,omitempty"`

	// --- Single-server multi-peer cross-witness arbitration ---
	DisableCrossWitness    bool     `koanf:"disable_cross_witness" json:"disable_cross_witness,omitempty"`
	WitnessServerIDs       []uint64 `koanf:"witness_server_ids" json:"witness_server_ids,omitempty"`
	WitnessMinReachable    int      `koanf:"witness_min_reachable" json:"witness_min_reachable,omitempty"`
	WitnessMaxProbers      int      `koanf:"witness_max_probers" json:"witness_max_probers,omitempty"`
	WitnessProbeTimeoutSec int      `koanf:"witness_probe_timeout_sec" json:"witness_probe_timeout_sec,omitempty"`
}

const (
	HABreakerStateClosed = "closed"
	HABreakerStateOpen   = "open"
	HABreakerStateGrace  = "grace"

	HAWatchdogStateIdle       = "idle"
	HAWatchdogStateHealthy    = "healthy"
	HAWatchdogStatePrimaryOut = "primary_down"

	HAWitnessStatusProbing          = "probing"
	HAWitnessStatusAliveProtected   = "alive_protected"
	HAWitnessStatusConfirmedOffline = "confirmed_offline"
)

type HAWitnessProbeDetail struct {
	WitnessID      uint64  `json:"witness_id"`
	WitnessName    string  `json:"witness_name"`
	WitnessCountry string  `json:"witness_country,omitempty"`
	Reachable      bool    `json:"reachable"`
	DelayMS        float64 `json:"delay_ms,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type HAWitnessRecordView struct {
	ServerID       uint64                 `json:"server_id"`
	ServerName     string                 `json:"server_name"`
	TargetIP       string                 `json:"target_ip"`
	Status         string                 `json:"status"` // probing | alive_protected | confirmed_offline
	ReachableCount int                    `json:"reachable_count"`
	TotalProbers   int                    `json:"total_probers"`
	Summary        string                 `json:"summary,omitempty"`
	DisconnectedAt time.Time              `json:"disconnected_at"`
	VerifiedAt     *time.Time             `json:"verified_at,omitempty"`
	Details        []HAWitnessProbeDetail `json:"details,omitempty"`
}

type HAHealthResponse struct {
	Status        string `json:"status"`
	Mode          string `json:"mode"`
	Version       string `json:"version"`
	BootTime      uint64 `json:"boot_time"`
	OnlineServers int    `json:"online_servers"`
	TotalServers  int    `json:"total_servers"`
	BreakerState  string `json:"breaker_state"`
	BreakerOpen   bool   `json:"breaker_open"`
}

type HAStatusView struct {
	Mode   string `json:"mode"` // "primary" | "standby"
	Config HAConfigView `json:"config"`

	// Self-health & storm breaker (Primary)
	OutboundHealthy     bool       `json:"outbound_healthy"`
	OutboundPassed      int        `json:"outbound_passed"`
	OutboundTotal       int        `json:"outbound_total"`
	OutboundLastCheckAt *time.Time `json:"outbound_last_check_at,omitempty"`
	BreakerState        string     `json:"breaker_state"` // closed | open | grace
	BreakerReason       string     `json:"breaker_reason,omitempty"`
	BreakerSince        *time.Time `json:"breaker_since,omitempty"`
	GraceUntil          *time.Time `json:"grace_until,omitempty"`
	OnlineServers       int        `json:"online_servers"`
	TotalServers        int        `json:"total_servers"`
	BaselineOnline      int        `json:"baseline_online"`
	RecentDropCount     int        `json:"recent_drop_count"`
	RecentDropCountries int        `json:"recent_drop_countries"`

	// Primary -> Standby sync status
	SyncConfigured  bool       `json:"sync_configured"`
	LastSyncAt      *time.Time `json:"last_sync_at,omitempty"`
	LastSyncOK      bool       `json:"last_sync_ok"`
	LastSyncMessage string     `json:"last_sync_message,omitempty"`

	// Standby watchdog status
	WatchdogState           string     `json:"watchdog_state"`
	PrimaryConsecutiveFails int        `json:"primary_consecutive_fails"`
	PrimaryLastCheckAt      *time.Time `json:"primary_last_check_at,omitempty"`
	PrimaryLastError        string     `json:"primary_last_error,omitempty"`

	// Single-server multi-peer cross-witness status
	WitnessEnabled        bool                  `json:"witness_enabled"`
	WitnessProtectedCount int                   `json:"witness_protected_count"`
	WitnessRecords        []HAWitnessRecordView `json:"witness_records,omitempty"`
}

type HAConfigView struct {
	StandbyMode             bool     `json:"standby_mode"`
	DisableSelfCheck        bool     `json:"disable_self_check"`
	SelfCheckTargets        []string `json:"self_check_targets"`
	StormMinOfflineCount    int      `json:"storm_min_offline_count"`
	StormMinOfflinePercent  int      `json:"storm_min_offline_percent"`
	StormRecoveryGraceSec   int      `json:"storm_recovery_grace_sec"`
	StandbySyncURL          string   `json:"standby_sync_url"`
	StandbySyncTokenMasked  string   `json:"standby_sync_token_masked"`
	HasStandbySyncToken     bool     `json:"has_standby_sync_token"`
	StandbySyncIntervalM    int      `json:"standby_sync_interval_min"`
	StandbyAgentEndpoint    string   `json:"standby_agent_endpoint"`
	StandbyAgentTLS         bool     `json:"standby_agent_tls"`
	StandbyAgentInsecure    bool     `json:"standby_agent_insecure_tls"`
	PrimaryHealthURL        string   `json:"primary_health_url"`
	PrimaryCheckIntervalSec int      `json:"primary_check_interval_sec"`
	PrimaryFailThreshold    int      `json:"primary_fail_threshold"`
	StandbyPublicURL        string   `json:"standby_public_url"`
	PasskeyRPID             string   `json:"passkey_rp_id"`
	DisableCrossWitness     bool     `json:"disable_cross_witness"`
	WitnessServerIDs        []uint64 `json:"witness_server_ids"`
	WitnessMinReachable     int      `json:"witness_min_reachable"`
	WitnessMaxProbers       int      `json:"witness_max_probers"`
	WitnessProbeTimeoutSec  int      `json:"witness_probe_timeout_sec"`
}

type HAConfigForm struct {
	DisableSelfCheck       *bool    `json:"disable_self_check,omitempty"`
	SelfCheckTargets       []string `json:"self_check_targets,omitempty"`
	StormMinOfflineCount   *int     `json:"storm_min_offline_count,omitempty"`
	StormMinOfflinePercent *int     `json:"storm_min_offline_percent,omitempty"`
	StormRecoveryGraceSec  *int     `json:"storm_recovery_grace_sec,omitempty"`
	StandbySyncURL         *string  `json:"standby_sync_url,omitempty"`
	StandbySyncToken       *string  `json:"standby_sync_token,omitempty"`
	StandbySyncIntervalM   *int     `json:"standby_sync_interval_min,omitempty"`
	StandbyAgentEndpoint   *string  `json:"standby_agent_endpoint,omitempty"`
	StandbyAgentTLS        *bool    `json:"standby_agent_tls,omitempty"`
	StandbyAgentInsecure   *bool    `json:"standby_agent_insecure_tls,omitempty"`
	PasskeyRPID            *string  `json:"passkey_rp_id,omitempty"`
	DisableCrossWitness    *bool    `json:"disable_cross_witness,omitempty"`
	WitnessServerIDs       []uint64 `json:"witness_server_ids,omitempty"`
	WitnessMinReachable    *int     `json:"witness_min_reachable,omitempty"`
	WitnessMaxProbers      *int     `json:"witness_max_probers,omitempty"`
	WitnessProbeTimeoutSec *int     `json:"witness_probe_timeout_sec,omitempty"`
}

type HASyncTelegram struct {
	Endpoint string  `json:"endpoint,omitempty"`
	BotToken string  `json:"bot_token,omitempty"`
	ChatIDs  []int64 `json:"chat_ids,omitempty"`
}

type HASyncUser struct {
	ID                 uint64    `json:"id"`
	Username           string    `json:"username"`
	Password           string    `json:"password"`
	Role               Role      `json:"role"`
	AgentSecret        string    `json:"agent_secret"`
	RejectPassword     bool      `json:"reject_password"`
	TokenVersion       uint64    `json:"token_version"`
	TOTPSecret         string    `json:"totp_secret"`
	TOTPEnabled        bool      `json:"totp_enabled"`
	TOTPRecoveryHashes string    `json:"totp_recovery_hashes"`
	TOTPLastUsedStep   int64     `json:"totp_last_used_step"`
	PasskeyUserHandle  string    `json:"passkey_user_handle"`
	PasskeyOnly        bool      `json:"passkey_only"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type HASyncPasskey struct {
	ID              uint64     `json:"id"`
	UserID          uint64     `json:"user_id"`
	CredentialID    string     `json:"credential_id"`
	PublicKey       []byte     `json:"public_key"`
	AttestationType string     `json:"attestation_type"`
	AAGUID          string     `json:"aaguid"`
	SignCount       uint32     `json:"sign_count"`
	CloneWarning    bool       `json:"clone_warning"`
	BackupEligible  bool       `json:"backup_eligible"`
	BackupState     bool       `json:"backup_state"`
	TransportsJSON  string     `json:"transports_json"`
	Name            string     `json:"name"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type HASyncTrustedDevice struct {
	ID         uint64     `json:"id"`
	UserID     uint64     `json:"user_id"`
	TokenHash  string     `json:"token_hash"`
	DeviceName string     `json:"device_name"`
	UserAgent  string     `json:"user_agent"`
	LastIP     string     `json:"last_ip"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt time.Time  `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type HASyncServer struct {
	ID           uint64    `json:"id"`
	UserID       uint64    `json:"user_id"`
	Name         string    `json:"name"`
	UUID         string    `json:"uuid"`
	Note         string    `json:"note"`
	PublicNote   string    `json:"public_note"`
	DisplayIndex int       `json:"display_index"`
	HideForGuest bool      `json:"hide_for_guest"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type HASyncPayload struct {
	SchemaVersion      int                   `json:"schema_version"`
	GeneratedAt        time.Time             `json:"generated_at"`
	PrimaryVersion     string                `json:"primary_version"`
	SiteName           string                `json:"site_name"`
	Language           string                `json:"language"`
	AgentSecretKey     string                `json:"agent_secret_key"`
	Users              []HASyncUser          `json:"users"`
	PasskeyCredentials []HASyncPasskey       `json:"passkey_credentials"`
	TrustedDevices     []HASyncTrustedDevice `json:"trusted_devices"`
	Servers            []HASyncServer        `json:"servers"`
	ServerGroups       []ServerGroup         `json:"server_groups"`
	ServerGroupServers []ServerGroupServer   `json:"server_group_servers"`
	Telegram           *HASyncTelegram       `json:"telegram,omitempty"`
}

type HAStandbyBootstrapGuide struct {
	StandbyPublicURL  string `json:"standby_public_url"`
	PrimaryHealthURL  string `json:"primary_health_url"`
	PasskeyRPID       string `json:"passkey_rp_id"`
	SyncToken         string `json:"sync_token"`
	ConfigYAML        string `json:"config_yaml"`
	DockerComposeYAML string `json:"docker_compose_yaml"`
}

type HAFallbackPushItem struct {
	ServerID   uint64   `json:"server_id"`
	ServerName string   `json:"server_name"`
	Success    bool     `json:"success"`
	Skipped    bool     `json:"skipped,omitempty"`
	Endpoints  []string `json:"endpoints,omitempty"`
	Message    string   `json:"message"`
}

type HAFallbackPushResult struct {
	Total       int                  `json:"total"`
	Succeeded   int                  `json:"succeeded"`
	Failed      int                  `json:"failed"`
	Skipped     int                  `json:"skipped"`
	StandbyAddr string               `json:"standby_addr,omitempty"`
	RelayAddrs  []string             `json:"relay_addrs,omitempty"`
	Items       []HAFallbackPushItem `json:"items"`
}

// HAStandbyPresenceEntry records when a server was actively reporting to Standby
// so Primary can seamlessly bridge OnlineSession continuity after an outage.
type HAStandbyPresenceEntry struct {
	ServerID  uint64    `json:"server_id"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type HAStandbyPresenceResponse struct {
	GeneratedAt time.Time                         `json:"generated_at"`
	Entries     map[uint64]HAStandbyPresenceEntry `json:"entries"`
}

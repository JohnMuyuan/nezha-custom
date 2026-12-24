package model

import "time"

const (
	RelayModeTCPUDP      = "tcp+udp"
	RelayModeTLS         = "tls"
	MinRelayAgentVersion = "2.12.0-custom.2"

	RelayNodeStatusIdle    = "idle"
	RelayNodeStatusActive  = "active"
	RelayNodeStatusStopped = "stopped"
	RelayNodeStatusError   = "error"

	RelayRouteStatusDirect     = "direct"
	RelayRouteStatusPending    = "pending"
	RelayRouteStatusSwitching  = "switching"
	RelayRouteStatusActive     = "active"
	RelayRouteStatusRolledBack = "rolled_back"
	RelayRouteStatusError      = "error"
)

// AgentRelayNode describes a managed server acting as a nezha-agent relay.
type AgentRelayNode struct {
	Common

	ServerID      uint64     `gorm:"uniqueIndex" json:"server_id"`
	ListenPort    int        `gorm:"not null" json:"listen_port"`
	PublicHost    string     `gorm:"size:255;not null" json:"public_host"`
	Mode          string     `gorm:"size:16;not null;default:'tcp+udp'" json:"mode"`
	UpstreamAddr  string     `gorm:"size:255;not null" json:"upstream_addr"`
	Enabled       bool       `gorm:"default:true" json:"enabled"`
	Status        string     `gorm:"size:24;not null;default:'idle'" json:"status"`
	LastMessage   string     `gorm:"type:text" json:"last_message"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	// CertPin is the SHA-256 of the relay's self-signed certificate (TLS mode).
	// Agents verify it, because no CA vouches for the relay.
	CertPin string `gorm:"size:64" json:"cert_sha256,omitempty"`
}

// AgentRelayRoute records the desired relay assignment for a managed server.
type AgentRelayRoute struct {
	Common

	ServerID      uint64     `gorm:"uniqueIndex" json:"server_id"`
	RelayNodeID   *uint64    `gorm:"index" json:"relay_node_id"` // nil means direct
	Status        string     `gorm:"size:24;not null;default:'direct'" json:"status"`
	PendingNonce  string     `gorm:"size:64" json:"-"`
	LastMessage   string     `gorm:"type:text" json:"last_message"`
	LastAppliedAt *time.Time `json:"last_applied_at,omitempty"`
}

type AgentRelayNodeForm struct {
	ServerID     uint64 `json:"server_id"`
	ListenPort   int    `json:"listen_port"`
	PublicHost   string `json:"public_host"`
	Mode         string `json:"mode"`
	UpstreamAddr string `json:"upstream_addr"`
	Deploy       *bool  `json:"deploy,omitempty"`
}

type AgentRelayRouteForm struct {
	RelayNodeID *uint64 `json:"relay_node_id"`
}

type AgentRelayNodeView struct {
	ID            uint64     `json:"id"`
	ServerID      uint64     `json:"server_id"`
	ServerName    string     `json:"server_name"`
	CountryCode   string     `json:"country_code,omitempty"`
	Online        bool       `json:"online"`
	AgentVersion  string     `json:"agent_version,omitempty"`
	VersionOK     bool       `json:"version_ok"`
	ListenPort    int        `json:"listen_port"`
	PublicHost    string     `json:"public_host"`
	Endpoint      string     `json:"endpoint"`
	Mode          string     `json:"mode"`
	UpstreamAddr  string     `json:"upstream_addr"`
	Enabled       bool       `json:"enabled"`
	Status        string     `json:"status"`
	LastMessage   string     `json:"last_message,omitempty"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	ClientCount   int        `json:"client_count"`
}

type AgentRelayRouteView struct {
	ServerID         uint64     `json:"server_id"`
	ServerName       string     `json:"server_name"`
	CountryCode      string     `json:"country_code,omitempty"`
	Platform         string     `json:"platform,omitempty"`
	AgentVersion     string     `json:"agent_version,omitempty"`
	PublicIPv4       string     `json:"public_ipv4,omitempty"`
	PublicIPv6       string     `json:"public_ipv6,omitempty"`
	Online           bool       `json:"online"`
	UDPOnly          bool       `json:"udp_only,omitempty"`
	IsRelayNode      bool       `json:"is_relay_node"`
	RelayNodeID      *uint64    `json:"relay_node_id"`
	RelayNodeName    string     `json:"relay_node_name,omitempty"`
	Status           string     `json:"status"`
	ConnectingIP     string     `json:"connecting_ip,omitempty"`
	ActualSource     string     `json:"actual_source"` // direct | relay | offline | unknown
	ActualRelayName  string     `json:"actual_relay_name,omitempty"`
	ActualRelayID    *uint64    `json:"actual_relay_id,omitempty"`
	SupportsFallback bool       `json:"supports_fallback"`
	LastMessage      string     `json:"last_message,omitempty"`
	LastAppliedAt    *time.Time `json:"last_applied_at,omitempty"`
}

type AgentRelayOverview struct {
	DefaultUpstream      string                `json:"default_upstream"`
	DirectTLS            bool                  `json:"direct_tls"`
	MinRelayAgentVersion string                `json:"min_relay_agent_version"`
	Nodes                []AgentRelayNodeView  `json:"nodes"`
	Routes               []AgentRelayRouteView `json:"routes"`
}

type AgentRelayManualScript struct {
	ServerID uint64 `json:"server_id"`
	Summary  string `json:"summary"`
	Endpoint string `json:"endpoint"`
	Script   string `json:"script"`
}

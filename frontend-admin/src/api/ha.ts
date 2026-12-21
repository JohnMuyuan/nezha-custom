import { FetcherMethod, fetcher } from "./api"

export interface HAWitnessProbeDetail {
    witness_id: number
    witness_name: string
    witness_country?: string
    reachable: boolean
    delay_ms?: number
    error?: string
}

export interface HAWitnessRecordView {
    server_id: number
    server_name: string
    target_ip: string
    status: "probing" | "alive_protected" | "confirmed_offline"
    reachable_count: number
    total_probers: number
    summary?: string
    disconnected_at: string
    verified_at?: string
    details?: HAWitnessProbeDetail[]
}

export interface HAConfigView {
    standby_mode: boolean
    disable_self_check: boolean
    self_check_targets: string[]
    storm_min_offline_count: number
    storm_min_offline_percent: number
    storm_recovery_grace_sec: number
    standby_sync_url: string
    standby_sync_token_masked: string
    has_standby_sync_token: boolean
    standby_sync_interval_min: number
    standby_agent_endpoint: string
    standby_agent_tls: boolean
    standby_agent_insecure_tls: boolean
    primary_health_url: string
    primary_check_interval_sec: number
    primary_fail_threshold: number
    standby_public_url: string
    passkey_rp_id: string
    disable_cross_witness: boolean
    witness_server_ids?: number[]
    witness_min_reachable: number
    witness_max_probers: number
    witness_probe_timeout_sec: number
}

export interface HAStatusView {
    mode: "primary" | "standby"
    config: HAConfigView
    outbound_healthy: boolean
    outbound_passed: number
    outbound_total: number
    outbound_last_check_at?: string
    breaker_state: "closed" | "open" | "grace"
    breaker_reason?: string
    breaker_since?: string
    grace_until?: string
    online_servers: number
    total_servers: number
    baseline_online: number
    recent_drop_count: number
    recent_drop_countries: number
    sync_configured: boolean
    last_sync_at?: string
    last_sync_ok: boolean
    last_sync_message?: string
    watchdog_state: "idle" | "healthy" | "primary_down"
    primary_consecutive_fails: number
    primary_last_check_at?: string
    primary_last_error?: string
    witness_enabled: boolean
    witness_protected_count: number
    witness_records?: HAWitnessRecordView[]
}

export interface HAConfigForm {
    disable_self_check?: boolean
    self_check_targets?: string[]
    storm_min_offline_count?: number
    storm_min_offline_percent?: number
    storm_recovery_grace_sec?: number
    standby_sync_url?: string
    standby_sync_token?: string
    standby_sync_interval_min?: number
    standby_agent_endpoint?: string
    standby_agent_tls?: boolean
    standby_agent_insecure_tls?: boolean
    passkey_rp_id?: string
    disable_cross_witness?: boolean
    witness_server_ids?: number[]
    witness_min_reachable?: number
    witness_max_probers?: number
    witness_probe_timeout_sec?: number
}

export interface HAStandbyBootstrapGuide {
    standby_public_url: string
    primary_health_url: string
    passkey_rp_id: string
    sync_token: string
    config_yaml: string
    docker_compose_yaml: string
}

export interface HAFallbackPushItem {
    server_id: number
    server_name: string
    success: boolean
    skipped?: boolean
    endpoints?: string[]
    message: string
}

export interface HAFallbackPushResult {
    total: number
    succeeded: number
    failed: number
    skipped: number
    standby_addr?: string
    relay_addrs?: string[]
    items: HAFallbackPushItem[]
}

export function getHAStatus(): Promise<HAStatusView> {
    return fetcher<HAStatusView>(FetcherMethod.GET, "/api/v1/ha/status")
}

export function updateHAConfig(form: HAConfigForm): Promise<HAStatusView> {
    return fetcher<HAStatusView>(FetcherMethod.PUT, "/api/v1/ha/config", form)
}

export function triggerStandbySyncNow(): Promise<HAStatusView> {
    return fetcher<HAStatusView>(FetcherMethod.POST, "/api/v1/ha/sync-now")
}

export function triggerHASelfCheckNow(): Promise<HAStatusView> {
    return fetcher<HAStatusView>(FetcherMethod.POST, "/api/v1/ha/self-check")
}

export function pushHAFallbackPool(serverIds?: number[]): Promise<HAFallbackPushResult> {
    return fetcher<HAFallbackPushResult>(FetcherMethod.POST, "/api/v1/ha/push-fallbacks", {
        server_ids: serverIds ?? [],
    })
}

export function getStandbyBootstrapGuide(): Promise<HAStandbyBootstrapGuide> {
    return fetcher<HAStandbyBootstrapGuide>(FetcherMethod.GET, "/api/v1/ha/standby-bootstrap")
}

export function testHAWitnessServer(serverId: number): Promise<HAWitnessRecordView> {
    return fetcher<HAWitnessRecordView>(FetcherMethod.POST, `/api/v1/ha/witness-test/${serverId}`)
}

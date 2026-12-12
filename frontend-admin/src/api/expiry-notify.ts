import { FetcherMethod, fetcher } from "./api"

export type ExpiryTriggerMode = "node_window" | "daily_digest" | "node_exact"
export type SMTPEncryptionMode = "ssl" | "starttls" | "none"

export interface ExpiryServerPreview {
    server_id: number
    server_name: string
    vendor?: string
    has_billing: boolean
    remain_days: number
    expiry_date_str?: string
    amount?: string
    cycle?: string
    auto_renewal: boolean
    in_window: boolean
    trigger_hit: boolean
    skipped_reason?: string
}

export interface ExpiryNotifyLog {
    id: number
    created_at: string
    trigger_source: "scheduled" | "manual" | "test_email" | "test_telegram" | string
    matched_count: number
    channels: string
    status: "ok" | "partial" | "error" | string
    summary: string
    detail: string
}

export interface ExpiryNotifyConfigView {
    enabled: boolean
    trigger_mode: ExpiryTriggerMode
    alert_days: string
    schedule_hour: number
    schedule_minute: number
    include_overdue: boolean
    skip_auto_renewal: boolean

    email_enabled: boolean
    smtp_host: string
    smtp_port: number
    smtp_encryption: SMTPEncryptionMode
    smtp_username: string
    smtp_password_masked: string
    has_smtp_password: boolean
    email_from: string
    email_from_name: string
    email_to: string
    email_subject_prefix: string

    telegram_enabled: boolean
    use_ai_ops_telegram: boolean
    telegram_bot_token_masked: string
    has_telegram_token: boolean
    telegram_endpoint: string
    telegram_chat_ids: string

    notification_group_id: number

    last_scheduled_date: string
    last_sent_at?: string
    last_sent_status: string
    last_sent_summary: string
    last_sent_count: number

    ai_ops_telegram_ready: boolean
    effective_telegram_hint: string
    server_timezone: string
    site_name: string
    tracked_count: number
    untracked_count: number
    window_count: number
    urgent_count: number
    window_cost_summary: string
    servers: ExpiryServerPreview[]
    logs: ExpiryNotifyLog[]
}

export interface ExpiryNotifyConfigUpdatePayload {
    enabled: boolean
    trigger_mode: ExpiryTriggerMode
    alert_days: string
    schedule_hour: number
    schedule_minute: number
    include_overdue: boolean
    skip_auto_renewal: boolean

    email_enabled: boolean
    smtp_host: string
    smtp_port: number
    smtp_encryption: SMTPEncryptionMode
    smtp_username: string
    smtp_password: string
    email_from: string
    email_from_name: string
    email_to: string
    email_subject_prefix: string

    telegram_enabled: boolean
    use_ai_ops_telegram: boolean
    telegram_bot_token: string
    telegram_endpoint: string
    telegram_chat_ids: string
    notification_group_id: number
}

export interface SMTPPreset {
    id: string
    label: string
    host: string
    port: number
    encryption: SMTPEncryptionMode
    hint: string
}

export const SMTP_PRESETS: SMTPPreset[] = [
    {
        id: "qq",
        label: "QQ 邮箱",
        host: "smtp.qq.com",
        port: 465,
        encryption: "ssl",
        hint: "密码处填写 QQ 邮箱生成的 16 位授权码",
    },
    {
        id: "163",
        label: "163 邮箱",
        host: "smtp.163.com",
        port: 465,
        encryption: "ssl",
        hint: "密码处填写 163 邮箱客户端授权码",
    },
    {
        id: "gmail",
        label: "Gmail",
        host: "smtp.gmail.com",
        port: 587,
        encryption: "starttls",
        hint: "开启两步验证后在 Google 账号中生成应用专用密码",
    },
    {
        id: "resend",
        label: "Resend SMTP",
        host: "smtp.resend.com",
        port: 465,
        encryption: "ssl",
        hint: "用户名填 resend，密码填 re_ 开头的 API Key",
    },
]

export function getExpiryNotifyConfig() {
    return fetcher<ExpiryNotifyConfigView>(FetcherMethod.GET, "/api/v1/expiry-notify/config")
}

export function updateExpiryNotifyConfig(payload: ExpiryNotifyConfigUpdatePayload) {
    return fetcher<ExpiryNotifyConfigView>(
        FetcherMethod.PUT,
        "/api/v1/expiry-notify/config",
        payload,
    )
}

export function testExpiryNotifyEmail(payload: ExpiryNotifyConfigUpdatePayload) {
    return fetcher<{ matched: number; message: string }>(
        FetcherMethod.POST,
        "/api/v1/expiry-notify/test-email",
        payload,
    )
}

export function testExpiryNotifyTelegram(payload: ExpiryNotifyConfigUpdatePayload) {
    return fetcher<{ matched: number; message: string }>(
        FetcherMethod.POST,
        "/api/v1/expiry-notify/test-telegram",
        payload,
    )
}

export function sendExpiryNotifyNow() {
    return fetcher<{ matched: number; message: string }>(
        FetcherMethod.POST,
        "/api/v1/expiry-notify/send-now",
    )
}

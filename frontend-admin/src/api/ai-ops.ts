import { FetcherMethod, fetcher } from "./api"

export type ReasoningEffort = "" | "none" | "minimal" | "low" | "medium" | "high" | "xhigh"

export interface ReasoningEffortOption {
    value: ReasoningEffort
    label: string
    shortLabel: string
}

export const REASONING_EFFORT_OPTIONS: ReasoningEffortOption[] = [
    { value: "", label: "跟随模型默认（不传 reasoning_effort）", shortLabel: "默认" },
    { value: "none", label: "关闭思考 (none) — 不支持时自动降级", shortLabel: "关闭" },
    { value: "minimal", label: "极简思考 (minimal) — 响应最快，适合快速核查", shortLabel: "极简" },
    { value: "low", label: "低强度 (low) — 推荐：上机验证快、兼顾准确", shortLabel: "低" },
    { value: "medium", label: "中强度 (medium) — 速度与推理均衡", shortLabel: "中" },
    { value: "high", label: "高强度 (high) — 复杂故障深度推理", shortLabel: "高" },
    { value: "xhigh", label: "极高强度 (xhigh) — 极难问题深度分析", shortLabel: "极高" },
]

export function formatReasoningEffortLabel(value?: string): string {
    const normalized = (value || "").trim().toLowerCase()
    const match = REASONING_EFFORT_OPTIONS.find((opt) => opt.value === normalized)
    return match ? match.shortLabel : "默认"
}

export interface AIOpsServerOption {
    id: number
    name: string
}

export interface AIOpsConfigView {
    enabled: boolean
    small_base_url: string
    small_api_key_masked: string
    has_small_key: boolean
    small_model: string
    small_reasoning_effort: string
    share_provider: boolean
    large_base_url: string
    large_api_key_masked: string
    has_large_key: boolean
    large_model: string
    large_reasoning_effort: string
    patrol_interval_min: number
    cpu_threshold: number
    mem_threshold: number
    disk_threshold: number
    cooldown_min: number
    offline_threshold_min: number
    offline_ignore_server_ids: string
    online_recovery_notify: boolean
    auto_self_heal: boolean
    notification_group_id: number
    telegram_enabled: boolean
    telegram_bot_token_masked: string
    has_telegram_token: boolean
    telegram_endpoint: string
    telegram_allowed_chat_ids: string
    security_enabled: boolean
    security_auto_respond: boolean
    security_interval_min: number
    trusted_ssh_ips: string
    outbound_spike_mbps: number
    conn_spike_threshold: number
    servers?: AIOpsServerOption[]
}

export interface AIOpsConfigUpdatePayload {
    enabled: boolean
    small_base_url: string
    small_api_key: string
    small_model: string
    small_reasoning_effort: string
    share_provider: boolean
    large_base_url: string
    large_api_key: string
    large_model: string
    large_reasoning_effort: string
    patrol_interval_min: number
    cpu_threshold: number
    mem_threshold: number
    disk_threshold: number
    cooldown_min: number
    offline_threshold_min: number
    offline_ignore_server_ids: string
    online_recovery_notify: boolean
    auto_self_heal: boolean
    notification_group_id: number
    telegram_enabled: boolean
    telegram_bot_token: string
    telegram_endpoint: string
    telegram_allowed_chat_ids: string
    security_enabled: boolean
    security_auto_respond: boolean
    security_interval_min: number
    trusted_ssh_ips: string
    outbound_spike_mbps: number
    conn_spike_threshold: number
}

export interface AIOpsToolStep {
    tool: string
    server_id?: number
    server_name?: string
    command?: string
    summary?: string
    output?: string
    duration_ms: number
    is_error?: boolean
}

export interface AIOpsChatSession {
    id: number
    created_at: string
    updated_at: string
    title: string
    source: string
}

export interface AIOpsChatMessage {
    id: number
    created_at: string
    session_id: number
    role: "user" | "assistant"
    content: string
    model_used?: string
    status: "done" | "running" | "error" | "cancelled"
    tool_steps_json?: string
}

export interface AIOpsSessionDetail {
    session: AIOpsChatSession
    messages: AIOpsChatMessage[]
}

export interface AIOpsIncident {
    id: number
    created_at: string
    updated_at: string
    server_id: number
    server_name: string
    trigger_type: string
    trigger_summary: string
    status:
        | "triaging"
        | "dismissed_by_small"
        | "diagnosing"
        | "reported"
        | "healed"
        | "resolved"
        | "refused"
        | "error"
    severity: "low" | "medium" | "high"
    small_verdict: string
    large_report: string
    tool_steps_json: string
    ssh_key_diff?: string
    can_restore_ssh_keys?: boolean
}

export interface LLMProviderPreset {
    id: string
    label: string
    badge: string
    baseUrl: string
    smallModel: string
    largeModel: string
    hint: string
}

export const LLM_PROVIDER_PRESETS: LLMProviderPreset[] = [
    {
        id: "deepseek",
        label: "DeepSeek 官方",
        badge: "性价比高",
        baseUrl: "https://api.deepseek.com/v1",
        smallModel: "deepseek-chat",
        largeModel: "deepseek-reasoner",
        hint: "推荐组合：V3 负责秒级初筛，R1 负责复杂故障推理与自动化容器运维",
    },
    {
        id: "siliconflow",
        label: "硅基流动 SiliconFlow",
        badge: "小模型极省",
        baseUrl: "https://api.siliconflow.cn/v1",
        smallModel: "Qwen/Qwen2.5-7B-Instruct",
        largeModel: "deepseek-ai/DeepSeek-V3",
        hint: "7B 小模型有免费额度，用来 24 小时初筛几乎 0 成本！",
    },
    {
        id: "openrouter",
        label: "OpenRouter 聚合",
        badge: "海外全模型",
        baseUrl: "https://openrouter.ai/api/v1",
        smallModel: "google/gemini-2.5-flash-lite",
        largeModel: "anthropic/claude-sonnet-4",
        hint: "一个 Key 同时调用 Flash-Lite 看门 + Claude Sonnet 排障运维",
    },
    {
        id: "gemini",
        label: "Google Gemini",
        badge: "官方兼容",
        baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
        smallModel: "gemini-2.5-flash-lite",
        largeModel: "gemini-2.5-pro",
        hint: "使用 Google AI Studio API Key，自带免费额度",
    },
    {
        id: "dashscope",
        label: "通义千问 (阿里云)",
        badge: "国内直连",
        baseUrl: "https://dashscope.aliyuncs.com/compatible-mode/v1",
        smallModel: "qwen-turbo",
        largeModel: "qwen-plus",
        hint: "阿里云百炼 API Key，国内与海外网络均可稳定访问",
    },
    {
        id: "custom",
        label: "OpenAI / 任意中转站",
        badge: "NewAPI",
        baseUrl: "https://api.openai.com/v1",
        smallModel: "gpt-4o-mini",
        largeModel: "gpt-4.1",
        hint: "支持任意兼容 OpenAI /v1/chat/completions 格式的自建或第三方中转站",
    },
]

export function getAIOpsConfig() {
    return fetcher<AIOpsConfigView>(FetcherMethod.GET, "/api/v1/ai-ops/config")
}

export function updateAIOpsConfig(payload: AIOpsConfigUpdatePayload) {
    return fetcher<AIOpsConfigView>(FetcherMethod.PUT, "/api/v1/ai-ops/config", payload)
}

export function testAIOpsModel(payload: {
    tier: "small" | "large"
    base_url: string
    api_key: string
    model: string
    reasoning_effort?: string
    share_provider: boolean
}) {
    return fetcher<{ reply: string; effective_reasoning_effort?: string; latency_ms: number }>(
        FetcherMethod.POST,
        "/api/v1/ai-ops/test-model",
        payload,
    )
}

export function postAIOpsChat(payload: {
    session_id: number
    prompt: string
    title?: string
    reasoning_effort?: string
}) {
    return fetcher<{ session_id: number; message_id: number }>(
        FetcherMethod.POST,
        "/api/v1/ai-ops/chat",
        payload,
    )
}

export function cancelAIOpsSession(sessionId: number) {
    return fetcher<{ cancelled: boolean }>(
        FetcherMethod.POST,
        `/api/v1/ai-ops/sessions/${sessionId}/cancel`,
    )
}

export function deleteAIOpsSession(sessionId: number) {
    return fetcher<{ deleted: number }>(
        FetcherMethod.DELETE,
        `/api/v1/ai-ops/sessions/${sessionId}`,
    )
}

export function triggerAIOpsPatrolNow() {
    return fetcher<{ started: boolean }>(FetcherMethod.POST, "/api/v1/ai-ops/patrol-now")
}

export function clearAIOpsIncidents() {
    return fetcher<{ cleared: boolean }>(FetcherMethod.DELETE, "/api/v1/ai-ops/incidents")
}

export function restoreServerSSHKeys(serverId: number) {
    return fetcher<{ restored: boolean; message: string }>(
        FetcherMethod.POST,
        `/api/v1/ai-ops/servers/${serverId}/restore-ssh-keys`,
    )
}

export function restoreIncidentQuarantinedSSHKeys(incidentId: number) {
    return fetcher<{ restored: boolean; message: string }>(
        FetcherMethod.POST,
        `/api/v1/ai-ops/incidents/${incidentId}/restore-quarantined-keys`,
    )
}

export function hasQuarantinedSSHKeysAction(inc: AIOpsIncident): boolean {
    if (inc.status !== "healed" || inc.server_id <= 0) return false
    const combined = `${inc.large_report || ""}\n${inc.tool_steps_json || ""}`
    if (combined.includes("/root/ai-sec-quarantine/authorized_keys")) return true
    return Boolean(inc.trigger_summary?.includes("/root/.ssh/authorized_keys"))
}

export function extractIncidentRollbackBrief(inc: AIOpsIncident): string {
    const report = inc.large_report || ""
    const lines: string[] = []

    const rollbackIdx = report.search(/【回滚\/恢复命令】|##\s*回滚|###\s*回滚/)
    if (rollbackIdx >= 0) {
        lines.push(report.slice(rollbackIdx).trim())
    }

    const quarantineMatches = Array.from(
        new Set(
            `${report}\n${inc.tool_steps_json || ""}`.match(
                /\/root\/ai-sec-quarantine\/[A-Za-z0-9._-]+/g,
            ) || [],
        ),
    ).filter((p) => !p.endsWith(".sha256"))
    if (quarantineMatches.length > 0) {
        lines.push(`隔离备份文件路径：${quarantineMatches.join("、")}`)
    }

    const steps = parseToolSteps(inc.tool_steps_json)
    const mutatingCmds = steps
        .filter((s) => s.tool === "exec_on_server" && s.command)
        .filter((s) =>
            /(ai-sec-quarantine|authorized_keys|nft\s|iptables|ufw\s|fail2ban|systemctl\s+(disable|stop|enable|start))/i.test(
                s.command || "",
            ),
        )
        .map((s) => s.command!.trim())
    if (mutatingCmds.length > 0 && rollbackIdx < 0) {
        lines.push(`当时执行的相关变更命令参考：\n\`\`\`bash\n${mutatingCmds.slice(-2).join("\n---\n")}\n\`\`\``)
    }

    if (lines.length === 0) {
        lines.push(`触发事件：${inc.trigger_summary || inc.trigger_type}`)
    }
    return lines.join("\n\n")
}

export function toggleServerOfflineIgnore(serverId: number, ignore: boolean) {
    return fetcher<AIOpsConfigView>(
        FetcherMethod.POST,
        `/api/v1/ai-ops/servers/${serverId}/toggle-offline-ignore`,
        { ignore },
    )
}

export function parseServerIDSet(csv?: string): Set<number> {
    const out = new Set<number>()
    if (!csv) return out
    for (const token of csv.split(/[,，;\s]+/)) {
        const n = Number(token.trim())
        if (Number.isInteger(n) && n > 0) out.add(n)
    }
    return out
}

export function formatServerIDSet(set: Set<number>): string {
    return Array.from(set)
        .filter((n) => Number.isInteger(n) && n > 0)
        .sort((a, b) => a - b)
        .join(",")
}

export function parseToolSteps(raw?: string): AIOpsToolStep[] {
    if (!raw) return []
    try {
        const parsed = JSON.parse(raw)
        return Array.isArray(parsed) ? parsed : []
    } catch {
        return []
    }
}

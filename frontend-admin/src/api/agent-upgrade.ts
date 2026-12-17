import { FetcherMethod, fetcher } from "./api"

export interface AgentUpgradeAsset {
    arch: string
    name: string
    size: number
    download_url: string
    sha256: string
}

export interface AgentUpgradeRelease {
    tag: string
    version: string
    published_at: string
    html_url: string
    assets: Record<string, AgentUpgradeAsset>
}

export interface AgentUpgradeRunRequest {
    server_ids: number[]
    tag?: string
    use_panel_proxy: boolean
    mirror_prefix?: string
    force?: boolean
}

export type AgentUpgradeStatus =
    | "pending"
    | "running"
    | "verifying"
    | "updated"
    | "skipped"
    | "offline"
    | "dispatched"
    | "failed"

export interface AgentUpgradeServerResult {
    server_id: number
    name: string
    platform?: string
    arch?: string
    old_version?: string
    new_version?: string
    status: AgentUpgradeStatus
    message?: string
}

export interface AgentUpgradeJob {
    id: string
    tag: string
    target_version: string
    use_panel_proxy: boolean
    done: boolean
    error?: string
    started_at: string
    finished_at?: string
    results: AgentUpgradeServerResult[]
}

export const getLatestAgentUpgradeRelease = async (params?: {
    tag?: string
    mirror_prefix?: string
    refresh?: boolean
}): Promise<AgentUpgradeRelease> => {
    const query: Record<string, string> = {}
    if (params?.tag?.trim()) query.tag = params.tag.trim()
    if (params?.mirror_prefix?.trim()) query.mirror_prefix = params.mirror_prefix.trim()
    if (params?.refresh) query.refresh = "1"
    return fetcher<AgentUpgradeRelease>(
        FetcherMethod.GET,
        "/api/v1/agent-upgrade/latest",
        Object.keys(query).length > 0 ? query : null,
    )
}

export const startBatchAgentUpgrade = async (
    payload: AgentUpgradeRunRequest,
): Promise<AgentUpgradeJob> => {
    return fetcher<AgentUpgradeJob>(FetcherMethod.POST, "/api/v1/agent-upgrade/run", payload)
}

export const getAgentUpgradeJob = async (jobId: string): Promise<AgentUpgradeJob> => {
    return fetcher<AgentUpgradeJob>(
        FetcherMethod.GET,
        `/api/v1/agent-upgrade/jobs/${encodeURIComponent(jobId)}`,
        null,
    )
}

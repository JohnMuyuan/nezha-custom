import { FetcherMethod, fetcher } from "./api"

export type RelayMode = "tcp+udp" | "tls"

export type RelayNodeStatus = "idle" | "active" | "stopped" | "error"

export type RelayRouteStatus =
    | "direct"
    | "pending"
    | "switching"
    | "active"
    | "rolled_back"
    | "error"

export interface AgentRelayNodeView {
    id: number
    server_id: number
    server_name: string
    country_code?: string
    online: boolean
    agent_version?: string
    version_ok: boolean
    listen_port: number
    public_host: string
    endpoint: string
    mode: RelayMode
    upstream_addr: string
    enabled: boolean
    status: RelayNodeStatus
    last_message?: string
    last_checked_at?: string
    client_count: number
}

export interface AgentRelayRouteView {
    server_id: number
    server_name: string
    country_code?: string
    platform?: string
    agent_version?: string
    public_ipv4?: string
    public_ipv6?: string
    online: boolean
    udp_only?: boolean
    is_relay_node: boolean
    relay_node_id: number | null
    relay_node_name?: string
    status: RelayRouteStatus
    connecting_ip?: string
    actual_source: "direct" | "relay" | "offline" | "unknown"
    actual_relay_name?: string
    actual_relay_id?: number | null
    supports_fallback: boolean
    last_message?: string
    last_applied_at?: string
}

export interface AgentRelayOverview {
    default_upstream: string
    direct_tls: boolean
    min_relay_agent_version: string
    nodes: AgentRelayNodeView[]
    routes: AgentRelayRouteView[]
}

export interface AgentRelayNodeForm {
    server_id: number
    listen_port: number
    public_host: string
    mode: RelayMode
    upstream_addr: string
    deploy?: boolean
}

export interface AgentRelayManualScript {
    server_id: number
    summary: string
    endpoint: string
    script: string
}

export function getAgentRelayOverview(): Promise<AgentRelayOverview> {
    return fetcher<AgentRelayOverview>(FetcherMethod.GET, "/api/v1/agent-relay/overview")
}

export function upsertAgentRelayNode(form: AgentRelayNodeForm): Promise<AgentRelayNodeView> {
    return fetcher<AgentRelayNodeView>(FetcherMethod.POST, "/api/v1/agent-relay/nodes", form)
}

export function deployAgentRelayNode(id: number): Promise<AgentRelayNodeView> {
    return fetcher<AgentRelayNodeView>(FetcherMethod.POST, `/api/v1/agent-relay/nodes/${id}/deploy`)
}

export function checkAgentRelayNode(id: number): Promise<AgentRelayNodeView> {
    return fetcher<AgentRelayNodeView>(FetcherMethod.POST, `/api/v1/agent-relay/nodes/${id}/check`)
}

export function stopAgentRelayNode(id: number, force = false): Promise<AgentRelayNodeView> {
    const suffix = force ? "?force=1" : ""
    return fetcher<AgentRelayNodeView>(
        FetcherMethod.POST,
        `/api/v1/agent-relay/nodes/${id}/stop${suffix}`,
    )
}

export function deleteAgentRelayNode(id: number, force = false): Promise<AgentRelayNodeView> {
    const params = force ? { force: "1" } : undefined
    return fetcher<AgentRelayNodeView>(
        FetcherMethod.DELETE,
        `/api/v1/agent-relay/nodes/${id}`,
        params,
    )
}

export function applyAgentRelayRoute(serverId: number, relayNodeId: number | null): Promise<any> {
    return fetcher(FetcherMethod.POST, `/api/v1/agent-relay/routes/${serverId}`, {
        relay_node_id: relayNodeId,
    })
}

export function clearAgentRelayRoute(serverId: number): Promise<{ cleared: boolean }> {
    return fetcher<{ cleared: boolean }>(
        FetcherMethod.DELETE,
        `/api/v1/agent-relay/routes/${serverId}`,
    )
}

export function getAgentRelayManualScript(
    serverId: number,
    relayNodeId: number | null,
): Promise<AgentRelayManualScript> {
    const params = relayNodeId ? { relay_node_id: String(relayNodeId) } : undefined
    return fetcher<AgentRelayManualScript>(
        FetcherMethod.GET,
        `/api/v1/agent-relay/routes/${serverId}/manual-script`,
        params,
    )
}

import {
    AgentRelayManualScript,
    AgentRelayNodeView,
    AgentRelayOverview,
    AgentRelayRouteView,
    RelayMode,
    RelayNodeStatus,
    RelayRouteStatus,
    applyAgentRelayRoute,
    checkAgentRelayNode,
    clearAgentRelayRoute,
    deleteAgentRelayNode,
    deployAgentRelayNode,
    getAgentRelayManualScript,
    getAgentRelayOverview,
    stopAgentRelayNode,
    upsertAgentRelayNode,
} from "@/api/agent-relay"
import { HAControlPanel } from "@/components/ha-control-panel"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { buildServerSeqMap, formatServerIdHint, getServerSeq } from "@/lib/server-seq"
import copy from "copy-to-clipboard"
import {
    Activity,
    AlertTriangle,
    ArrowRight,
    CheckCircle2,
    Clock,
    Copy,
    Loader2,
    Pencil,
    Play,
    Plus,
    RefreshCw,
    RotateCcw,
    Search,
    Server,
    Shield,
    Square,
    Terminal,
    Trash2,
    X,
    XCircle,
} from "lucide-react"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { Link } from "react-router-dom"
import { toast } from "sonner"

type RouteFilter = "all" | "routed" | "attention" | "direct"

function nodeStatusBadge(status: RelayNodeStatus) {
    switch (status) {
        case "active":
            return {
                label: "运行中",
                cls: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 border-emerald-500/30",
            }
        case "stopped":
            return {
                label: "已停止",
                cls: "bg-muted text-muted-foreground border-border",
            }
        case "error":
            return {
                label: "异常",
                cls: "bg-destructive/15 text-destructive border-destructive/30",
            }
        default:
            return {
                label: "未部署",
                cls: "bg-amber-500/15 text-amber-700 dark:text-amber-300 border-amber-500/30",
            }
    }
}

function routeStatusBadge(status: RelayRouteStatus) {
    switch (status) {
        case "active":
            return {
                label: "已生效",
                cls: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
                icon: CheckCircle2,
            }
        case "switching":
            return {
                label: "切换中",
                cls: "bg-sky-500/15 text-sky-700 dark:text-sky-300",
                icon: Loader2,
                spin: true,
            }
        case "pending":
            return {
                label: "待上线切换",
                cls: "bg-amber-500/15 text-amber-700 dark:text-amber-300",
                icon: Clock,
            }
        case "rolled_back":
            return {
                label: "已自动回滚",
                cls: "bg-orange-500/15 text-orange-700 dark:text-orange-300",
                icon: RotateCcw,
            }
        case "error":
            return {
                label: "失败",
                cls: "bg-destructive/15 text-destructive",
                icon: XCircle,
            }
        default:
            return {
                label: "直连",
                cls: "bg-muted text-muted-foreground",
                icon: CheckCircle2,
            }
    }
}

function errMsg(err: unknown): string {
    if (err instanceof Error && err.message) return err.message
    return String(err || "操作失败")
}

export default function AgentRelayPage() {
    const [overview, setOverview] = useState<AgentRelayOverview | null>(null)
    const [loading, setLoading] = useState(true)
    const [refreshing, setRefreshing] = useState(false)
    const [busyNodes, setBusyNodes] = useState<Record<number, string>>({})
    const [busyRoutes, setBusyRoutes] = useState<Record<number, boolean>>({})
    const [draftTargets, setDraftTargets] = useState<Record<number, number | null>>({})
    const [search, setSearch] = useState("")
    const [filter, setFilter] = useState<RouteFilter>("all")

    // Node create/edit dialog
    const nodeDialogRef = useRef<HTMLDialogElement>(null)
    const [nodeDialogOpen, setNodeDialogOpen] = useState(false)
    const [editingNode, setEditingNode] = useState<AgentRelayNodeView | null>(null)
    const [formServerId, setFormServerId] = useState<number>(0)
    const [formPort, setFormPort] = useState<string>("20070")
    const [formHost, setFormHost] = useState<string>("")
    const [formMode, setFormMode] = useState<RelayMode>("tcp+udp")
    const [formUpstream, setFormUpstream] = useState<string>("")
    const [savingNode, setSavingNode] = useState(false)

    // Manual script dialog
    const scriptDialogRef = useRef<HTMLDialogElement>(null)
    const [manualScript, setManualScript] = useState<AgentRelayManualScript | null>(null)
    const [scriptServerName, setScriptServerName] = useState("")

    const loadOverview = useCallback(async (silent = false) => {
        if (!silent) setRefreshing(true)
        try {
            const data = await getAgentRelayOverview()
            setOverview(data)
            setDraftTargets((prev) => {
                const next: Record<number, number | null> = {}
                for (const r of data.routes) {
                    next[r.server_id] =
                        r.server_id in prev ? prev[r.server_id] : (r.relay_node_id ?? null)
                }
                return next
            })
        } catch (err) {
            if (!silent) toast.error(`加载中转路由失败：${errMsg(err)}`)
        } finally {
            setLoading(false)
            setRefreshing(false)
        }
    }, [])

    useEffect(() => {
        void loadOverview(false)
    }, [loadOverview])

    const serverSeqMap = useMemo(() => buildServerSeqMap(overview?.routes), [overview?.routes])

    const hasSwitching = useMemo(
        () => overview?.routes.some((r) => r.status === "switching") ?? false,
        [overview],
    )

    useEffect(() => {
        if (!hasSwitching) return
        const timer = window.setInterval(() => {
            void loadOverview(true)
        }, 2500)
        return () => window.clearInterval(timer)
    }, [hasSwitching, loadOverview])

    useEffect(() => {
        const dlg = nodeDialogRef.current
        if (!dlg) return
        if (nodeDialogOpen && !dlg.open) dlg.showModal()
        else if (!nodeDialogOpen && dlg.open) dlg.close()
    }, [nodeDialogOpen])

    useEffect(() => {
        const dlg = scriptDialogRef.current
        if (!dlg) return
        if (manualScript && !dlg.open) dlg.showModal()
        else if (!manualScript && dlg.open) dlg.close()
    }, [manualScript])

    const eligibleRelayCandidates = useMemo(() => {
        if (!overview) return []
        return overview.routes.filter((r) => {
            if (r.platform && r.platform.toLowerCase().includes("windows")) return false
            if (editingNode && r.server_id === editingNode.server_id) return true
            if (r.is_relay_node) return false
            if (r.relay_node_id !== null) return false
            return true
        })
    }, [overview, editingNode])

    const openCreateNode = () => {
        setEditingNode(null)
        const first =
            eligibleRelayCandidates.find((r) => r.online && r.supports_fallback) ??
            eligibleRelayCandidates.find((r) => r.online) ??
            eligibleRelayCandidates[0]
        setFormServerId(first?.server_id ?? 0)
        setFormHost(first?.public_ipv4 || first?.public_ipv6 || "")
        setFormPort("20070")
        setFormMode("tcp+udp")
        setFormUpstream(overview?.default_upstream || "")
        setNodeDialogOpen(true)
    }

    const openEditNode = (node: AgentRelayNodeView) => {
        setEditingNode(node)
        setFormServerId(node.server_id)
        setFormHost(node.public_host)
        setFormPort(String(node.listen_port))
        setFormMode(node.mode)
        setFormUpstream(node.upstream_addr)
        setNodeDialogOpen(true)
    }

    const handleSelectCandidate = (sid: number) => {
        setFormServerId(sid)
        const found = overview?.routes.find((r) => r.server_id === sid)
        if (found) {
            setFormHost(found.public_ipv4 || found.public_ipv6 || "")
        }
    }

    const handleSaveNode = async (e: React.SyntheticEvent, deployNow: boolean) => {
        e.preventDefault()
        if (!formServerId) {
            toast.error("请选择一台服务器")
            return
        }
        const portNum = Number.parseInt(formPort, 10)
        if (!Number.isFinite(portNum) || portNum < 1 || portNum > 65535) {
            toast.error("端口必须在 1 到 65535 之间")
            return
        }
        setSavingNode(true)
        try {
            const res = await upsertAgentRelayNode({
                server_id: formServerId,
                listen_port: portNum,
                public_host: formHost.trim(),
                mode: formMode,
                upstream_addr: formUpstream.trim(),
                deploy: deployNow,
            })
            toast.success(
                deployNow
                    ? `中转节点 ${res.server_name} 已启动（${res.endpoint}）`
                    : `已保存中转节点 ${res.server_name}`,
            )
            setNodeDialogOpen(false)
            await loadOverview(true)
        } catch (err) {
            toast.error(errMsg(err))
            await loadOverview(true)
        } finally {
            setSavingNode(false)
        }
    }

    const runNodeAction = async (
        node: AgentRelayNodeView,
        label: string,
        fn: () => Promise<unknown>,
    ) => {
        setBusyNodes((prev) => ({ ...prev, [node.id]: label }))
        try {
            await fn()
            toast.success(`${node.server_name}：${label}成功`)
            await loadOverview(true)
        } catch (err) {
            toast.error(`${node.server_name} ${label}失败：${errMsg(err)}`)
            await loadOverview(true)
        } finally {
            setBusyNodes((prev) => {
                const next = { ...prev }
                delete next[node.id]
                return next
            })
        }
    }

    const handleDeleteNode = async (node: AgentRelayNodeView) => {
        const force = node.client_count > 0
        const msg = force
            ? `仍有 ${node.client_count} 台服务器挂载在「${node.server_name}」上，强制删除会卸载中转服务并将这些节点标记为待切回直连，确认继续？`
            : `确认停止并移除中转节点「${node.server_name}」？`
        if (!window.confirm(msg)) return
        await runNodeAction(node, "移除", () => deleteAgentRelayNode(node.id, force))
    }

    const handleRevertAllClients = async (node: AgentRelayNodeView) => {
        if (!overview) return
        const clients = overview.routes.filter((r) => r.relay_node_id === node.id)
        if (clients.length === 0) return
        if (
            !window.confirm(
                `将把挂载在「${node.server_name}」上的 ${clients.length} 台服务器全部切回直连（离线节点将排队待上线切换），确认继续？`,
            )
        ) {
            return
        }
        setBusyNodes((prev) => ({ ...prev, [node.id]: "切回中" }))
        let okCount = 0
        for (const c of clients) {
            try {
                await applyAgentRelayRoute(c.server_id, null)
                okCount++
            } catch (err) {
                toast.error(`${c.server_name} 切回失败：${errMsg(err)}`)
            }
        }
        if (okCount > 0) {
            toast.success(`已为 ${okCount}/${clients.length} 台服务器下发切回直连指令`)
        }
        setBusyNodes((prev) => {
            const next = { ...prev }
            delete next[node.id]
            return next
        })
        setDraftTargets((prev) => {
            const next = { ...prev }
            for (const c of clients) next[c.server_id] = null
            return next
        })
        await loadOverview(true)
    }

    const handleApplyRoute = async (row: AgentRelayRouteView, targetNodeId: number | null) => {
        setBusyRoutes((prev) => ({ ...prev, [row.server_id]: true }))
        try {
            const res = await applyAgentRelayRoute(row.server_id, targetNodeId)
            setDraftTargets((prev) => ({ ...prev, [row.server_id]: targetNodeId }))
            if (res?.status === "pending") {
                toast.info(`${row.server_name} 当前离线，已加入待上线自动切换队列`)
            } else {
                toast.success(
                    `${row.server_name} 预检通过并已触发重启，正在等待新路线确认（45 秒未连回将自动回滚）`,
                )
            }
            await loadOverview(true)
        } catch (err) {
            toast.error(`${row.server_name} 切换失败：${errMsg(err)}`)
            await loadOverview(true)
        } finally {
            setBusyRoutes((prev) => {
                const next = { ...prev }
                delete next[row.server_id]
                return next
            })
        }
    }

    const handleClearRoute = async (row: AgentRelayRouteView) => {
        setBusyRoutes((prev) => ({ ...prev, [row.server_id]: true }))
        try {
            await clearAgentRelayRoute(row.server_id)
            setDraftTargets((prev) => ({ ...prev, [row.server_id]: null }))
            toast.success(`已清除 ${row.server_name} 的路由记录`)
            await loadOverview(true)
        } catch (err) {
            toast.error(errMsg(err))
        } finally {
            setBusyRoutes((prev) => {
                const next = { ...prev }
                delete next[row.server_id]
                return next
            })
        }
    }

    const handleOpenManualScript = async (row: AgentRelayRouteView) => {
        const selected = draftTargets[row.server_id] ?? row.relay_node_id ?? null
        try {
            const data = await getAgentRelayManualScript(row.server_id, selected)
            setScriptServerName(row.server_name)
            setManualScript(data)
        } catch (err) {
            toast.error(`生成手动命令失败：${errMsg(err)}`)
        }
    }

    const filteredRoutes = useMemo(() => {
        if (!overview) return []
        const q = search.trim().toLowerCase()
        return overview.routes.filter((r) => {
            if (filter === "routed" && r.relay_node_id === null && r.actual_source !== "relay") {
                return false
            }
            if (filter === "direct" && (r.relay_node_id !== null || r.actual_source === "relay")) {
                return false
            }
            if (
                filter === "attention" &&
                r.online &&
                r.status !== "error" &&
                r.status !== "rolled_back" &&
                r.status !== "pending"
            ) {
                return false
            }
            if (!q) return true
            const qNum = q.startsWith("#") ? q.slice(1) : q
            const seq = getServerSeq(serverSeqMap, r.server_id)
            return (
                r.server_name.toLowerCase().includes(q) ||
                String(seq) === qNum ||
                String(r.server_id) === qNum ||
                (r.connecting_ip || "").toLowerCase().includes(q) ||
                (r.public_ipv4 || "").toLowerCase().includes(q)
            )
        })
    }, [overview, search, filter, serverSeqMap])

    const stats = useMemo(() => {
        const nodes = overview?.nodes ?? []
        const routes = overview?.routes ?? []
        return {
            activeNodes: nodes.filter((n) => n.status === "active").length,
            totalNodes: nodes.length,
            routedCount: routes.filter((r) => r.relay_node_id !== null).length,
            actualRelayCount: routes.filter((r) => r.actual_source === "relay").length,
            pendingCount: routes.filter((r) => r.status === "pending").length,
        }
    }, [overview])

    const selectedCandidate = overview?.routes.find((r) => r.server_id === formServerId)

    if (loading && !overview) {
        return (
            <div className="mx-auto flex max-w-7xl items-center justify-center gap-2 p-12 text-sm text-muted-foreground">
                <Loader2 className="h-4 w-4 animate-spin" />
                正在加载中转路由配置...
            </div>
        )
    }

    return (
        <div className="mx-auto max-w-7xl space-y-6 px-3 pb-10">
            <div className="mt-6 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div>
                    <h1 className="text-3xl font-bold tracking-tight">中转路由</h1>
                    <p className="mt-1 text-xs text-muted-foreground">
                        通过 Agent 自动部署独立{" "}
                        <code className="rounded bg-muted px-1 py-0.5 text-xs">nezha-relay</code>{" "}
                        服务，为弱网或国内节点指定中转线路；支持切换前预检、45
                        秒未重连自动回滚与离线排队自动下发。
                    </p>
                </div>
                <div className="flex items-center gap-2">
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={() => void loadOverview(false)}
                        disabled={refreshing}
                    >
                        <RefreshCw className={`mr-1.5 h-4 w-4 ${refreshing ? "animate-spin" : ""}`} />
                        刷新
                    </Button>
                    <Button size="sm" onClick={openCreateNode}>
                        <Plus className="mr-1.5 h-4 w-4" />
                        添加中转节点
                    </Button>
                </div>
            </div>

            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                <Card>
                    <CardHeader className="pb-2">
                        <CardDescription>运行中中转节点</CardDescription>
                        <CardTitle className="text-2xl tabular-nums">
                            {stats.activeNodes} / {stats.totalNodes}
                        </CardTitle>
                    </CardHeader>
                </Card>
                <Card>
                    <CardHeader className="pb-2">
                        <CardDescription>已分配中转的节点</CardDescription>
                        <CardTitle className="text-2xl tabular-nums">
                            {stats.routedCount}
                            {stats.pendingCount > 0 && (
                                <span className="ml-2 text-xs font-normal text-amber-600 dark:text-amber-400">
                                    ({stats.pendingCount} 待上线)
                                </span>
                            )}
                        </CardTitle>
                    </CardHeader>
                </Card>
                <Card>
                    <CardHeader className="pb-2">
                        <CardDescription>实际经由中转接入</CardDescription>
                        <CardTitle className="text-2xl tabular-nums">
                            {stats.actualRelayCount}
                        </CardTitle>
                    </CardHeader>
                </Card>
                <Card>
                    <CardHeader className="pb-2">
                        <CardDescription>默认直连母鸡地址</CardDescription>
                        <CardTitle className="truncate text-base font-mono">
                            {overview?.default_upstream || "-"}
                            {overview?.direct_tls && (
                                <span className="ml-1.5 rounded bg-sky-500/15 px-1.5 py-0.5 font-sans text-[11px] font-medium text-sky-600 dark:text-sky-300">
                                    TLS
                                </span>
                            )}
                        </CardTitle>
                    </CardHeader>
                </Card>
            </div>

            <HAControlPanel />

            <section className="space-y-3">
                <div className="flex items-center justify-between">
                    <h2 className="flex items-center gap-2 text-lg font-semibold">
                        <Server className="h-5 w-5 text-primary" />
                        中转节点
                    </h2>
                    <span className="text-xs text-muted-foreground">
                        中转机需运行 Agent ≥ {overview?.min_relay_agent_version}（被控机无需升级）
                    </span>
                </div>

                {!overview?.nodes.length ? (
                    <Card className="border-dashed">
                        <CardContent className="flex flex-col items-center justify-center gap-3 py-10 text-center">
                            <p className="text-sm text-muted-foreground">
                                尚未添加中转节点。建议选择一台三网优化（如 CN2 GIA / 9929 / CMIN2）的在线 Linux 服务器。
                            </p>
                            <Button size="sm" onClick={openCreateNode}>
                                <Plus className="mr-1.5 h-4 w-4" />
                                添加第一台中转节点
                            </Button>
                        </CardContent>
                    </Card>
                ) : (
                    <div className="grid gap-4 lg:grid-cols-2">
                        {overview.nodes.map((node) => {
                            const badge = nodeStatusBadge(node.status)
                            const busy = busyNodes[node.id]
                            return (
                                <Card key={node.id} className="flex flex-col justify-between">
                                    <CardHeader className="pb-3">
                                        <div className="flex flex-wrap items-start justify-between gap-2">
                                            <div className="min-w-0">
                                                <CardTitle className="flex flex-wrap items-center gap-2 text-base">
                                                    <span
                                                        className={`inline-block h-2 w-2 rounded-full ${
                                                            node.online
                                                                ? "bg-emerald-500"
                                                                : "bg-muted-foreground/40"
                                                        }`}
                                                        title={node.online ? "在线" : "离线"}
                                                    />
                                                    <span
                                                        className="truncate"
                                                        title={formatServerIdHint(node.server_id)}
                                                    >
                                                        #{getServerSeq(serverSeqMap, node.server_id)}{" "}
                                                        {node.server_name}
                                                    </span>
                                                    {node.country_code && (
                                                        <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-normal text-muted-foreground">
                                                            {node.country_code}
                                                        </span>
                                                    )}
                                                </CardTitle>
                                            </div>
                                            <div className="flex items-center gap-1.5">
                                                <span className="rounded-full border border-border bg-muted/60 px-2 py-0.5 text-[11px] font-medium">
                                                    {node.mode === "tls" ? (
                                                        <span className="inline-flex items-center gap-1 text-sky-700 dark:text-sky-300">
                                                            <Shield className="h-3 w-3" />
                                                            TLS 加密
                                                        </span>
                                                    ) : (
                                                        "TCP+UDP"
                                                    )}
                                                </span>
                                                <span
                                                    className={`rounded-full border px-2 py-0.5 text-[11px] font-medium ${badge.cls}`}
                                                >
                                                    {badge.label}
                                                </span>
                                            </div>
                                        </div>
                                    </CardHeader>
                                    <CardContent className="space-y-3 text-xs">
                                        {!node.version_ok && (
                                            <div className="flex items-center justify-between gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-amber-800 dark:text-amber-300">
                                                <span className="flex items-center gap-1.5">
                                                    <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                                                    当前 Agent 版本 {node.agent_version || "未知"}，请先一键升级到{" "}
                                                    {overview.min_relay_agent_version}+
                                                </span>
                                                <Link
                                                    to="/dashboard/"
                                                    className="shrink-0 font-semibold underline"
                                                >
                                                    去升级
                                                </Link>
                                            </div>
                                        )}

                                        <div className="grid grid-cols-2 gap-x-4 gap-y-1.5 rounded-lg bg-muted/40 p-3">
                                            <div>
                                                <span className="text-muted-foreground">对外入口：</span>
                                                <span className="font-mono font-medium">{node.endpoint}</span>
                                            </div>
                                            <div>
                                                <span className="text-muted-foreground">上游母鸡：</span>
                                                <span className="font-mono">{node.upstream_addr}</span>
                                            </div>
                                            <div>
                                                <span className="text-muted-foreground">挂载节点：</span>
                                                <span className="font-medium tabular-nums">
                                                    {node.client_count} 台
                                                </span>
                                            </div>
                                            <div>
                                                <span className="text-muted-foreground">Agent 版本：</span>
                                                <span className="font-mono">
                                                    {node.agent_version || "未知"}
                                                </span>
                                            </div>
                                        </div>

                                        {node.last_message && (
                                            <p
                                                className="truncate text-muted-foreground"
                                                title={node.last_message}
                                            >
                                                {node.last_message}
                                            </p>
                                        )}

                                        <div className="flex flex-wrap items-center gap-1.5 pt-1">
                                            <Button
                                                variant="outline"
                                                size="sm"
                                                className="h-7 px-2.5 text-xs"
                                                disabled={Boolean(busy) || !node.online}
                                                onClick={() =>
                                                    void runNodeAction(node, "检测", () =>
                                                        checkAgentRelayNode(node.id),
                                                    )
                                                }
                                            >
                                                <Activity className="mr-1 h-3.5 w-3.5" />
                                                检测
                                            </Button>
                                            <Button
                                                variant="outline"
                                                size="sm"
                                                className="h-7 px-2.5 text-xs"
                                                disabled={Boolean(busy) || !node.online || !node.version_ok}
                                                onClick={() =>
                                                    void runNodeAction(node, "部署", () =>
                                                        deployAgentRelayNode(node.id),
                                                    )
                                                }
                                            >
                                                {busy === "部署" ? (
                                                    <Loader2 className="mr-1 h-3.5 w-3.5 animate-spin" />
                                                ) : (
                                                    <Play className="mr-1 h-3.5 w-3.5" />
                                                )}
                                                {node.status === "active" ? "重新部署" : "启动"}
                                            </Button>
                                            <Button
                                                variant="outline"
                                                size="sm"
                                                className="h-7 px-2.5 text-xs"
                                                disabled={Boolean(busy)}
                                                onClick={() => openEditNode(node)}
                                            >
                                                <Pencil className="mr-1 h-3.5 w-3.5" />
                                                编辑
                                            </Button>
                                            {node.client_count > 0 && (
                                                <Button
                                                    variant="outline"
                                                    size="sm"
                                                    className="h-7 px-2.5 text-xs"
                                                    disabled={Boolean(busy)}
                                                    onClick={() => void handleRevertAllClients(node)}
                                                >
                                                    <RotateCcw className="mr-1 h-3.5 w-3.5" />
                                                    全部切回直连
                                                </Button>
                                            )}
                                            {node.status === "active" && (
                                                <Button
                                                    variant="outline"
                                                    size="sm"
                                                    className="h-7 px-2.5 text-xs"
                                                    disabled={Boolean(busy) || node.client_count > 0}
                                                    title={
                                                        node.client_count > 0
                                                            ? "请先将挂载节点全部切回直连"
                                                            : "停止 nezha-relay 服务"
                                                    }
                                                    onClick={() =>
                                                        void runNodeAction(node, "停止", () =>
                                                            stopAgentRelayNode(node.id, false),
                                                        )
                                                    }
                                                >
                                                    <Square className="mr-1 h-3 w-3" />
                                                    停止
                                                </Button>
                                            )}
                                            <Button
                                                variant="ghost"
                                                size="sm"
                                                className="ml-auto h-7 px-2 text-xs text-destructive hover:text-destructive"
                                                disabled={Boolean(busy)}
                                                onClick={() => void handleDeleteNode(node)}
                                            >
                                                <Trash2 className="mr-1 h-3.5 w-3.5" />
                                                移除
                                            </Button>
                                        </div>
                                    </CardContent>
                                </Card>
                            )
                        })}
                    </div>
                )}
            </section>

            <section className="space-y-3">
                <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                    <h2 className="text-lg font-semibold">被控机路由分配</h2>
                    <div className="flex flex-wrap items-center gap-2">
                        <div className="relative">
                            <Search className="pointer-events-none absolute left-2.5 top-2 h-4 w-4 text-muted-foreground" />
                            <Input
                                value={search}
                                onChange={(e) => setSearch(e.target.value)}
                                placeholder="搜索名称 / ID / IP..."
                                className="h-8 w-52 pl-8 text-xs"
                            />
                        </div>
                        <div className="flex items-center rounded-md border bg-muted/40 p-0.5 text-xs">
                            {(
                                [
                                    ["all", "全部"],
                                    ["routed", "中转"],
                                    ["attention", "离线/异常"],
                                    ["direct", "直连"],
                                ] as [RouteFilter, string][]
                            ).map(([k, label]) => (
                                <button
                                    key={k}
                                    type="button"
                                    onClick={() => setFilter(k)}
                                    className={`rounded px-2.5 py-1 font-medium transition-colors ${
                                        filter === k
                                            ? "bg-background text-foreground shadow-xs"
                                            : "text-muted-foreground hover:text-foreground"
                                    }`}
                                >
                                    {label}
                                </button>
                            ))}
                        </div>
                    </div>
                </div>

                <Card>
                    <div className="overflow-x-auto">
                        <table className="w-full text-left text-xs">
                            <thead className="border-b bg-muted/40 text-muted-foreground">
                                <tr>
                                    <th className="px-4 py-2.5 font-medium">服务器</th>
                                    <th className="px-4 py-2.5 font-medium">实际入站来源</th>
                                    <th className="px-4 py-2.5 font-medium">目标路线</th>
                                    <th className="px-4 py-2.5 font-medium">状态</th>
                                    <th className="px-4 py-2.5 text-right font-medium">操作</th>
                                </tr>
                            </thead>
                            <tbody className="divide-y">
                                {filteredRoutes.map((row) => {
                                    const st = routeStatusBadge(row.status)
                                    const StIcon = st.icon
                                    const selected =
                                        row.server_id in draftTargets
                                            ? draftTargets[row.server_id]
                                            : (row.relay_node_id ?? null)
                                    const changed = selected !== (row.relay_node_id ?? null)
                                    const busy = Boolean(busyRoutes[row.server_id])
                                    const isWin =
                                        row.platform?.toLowerCase().includes("windows") ?? false
                                    const mismatchFallback =
                                        row.relay_node_id !== null &&
                                        row.status === "active" &&
                                        row.actual_source === "direct"

                                    return (
                                        <tr key={row.server_id} className="hover:bg-muted/20">
                                            <td className="px-4 py-3 align-top">
                                                <div className="flex items-center gap-1.5 font-medium">
                                                    <span
                                                        className={`inline-block h-2 w-2 shrink-0 rounded-full ${
                                                            row.online
                                                                ? row.udp_only
                                                                    ? "bg-amber-500"
                                                                    : "bg-emerald-500"
                                                                : "bg-muted-foreground/40"
                                                        }`}
                                                    />
                                                    <span title={formatServerIdHint(row.server_id)}>
                                                        #{getServerSeq(serverSeqMap, row.server_id)}{" "}
                                                        {row.server_name}
                                                    </span>
                                                    {row.country_code && (
                                                        <span className="rounded bg-muted px-1 py-0.5 text-[10px] font-normal text-muted-foreground">
                                                            {row.country_code}
                                                        </span>
                                                    )}
                                                    {row.udp_only && (
                                                        <span className="rounded bg-amber-500/15 px-1 py-0.5 text-[10px] text-amber-700 dark:text-amber-300">
                                                            仅UDP保活
                                                        </span>
                                                    )}
                                                </div>
                                                <div className="mt-0.5 flex items-center gap-2 text-[11px] text-muted-foreground">
                                                    <span>{row.public_ipv4 || row.public_ipv6 || "-"}</span>
                                                    {row.agent_version && (
                                                        <span className="font-mono">{row.agent_version}</span>
                                                    )}
                                                    {row.supports_fallback && !row.is_relay_node && (
                                                        <span className="rounded bg-emerald-500/10 px-1 text-[10px] text-emerald-700 dark:text-emerald-300">
                                                            支持保底
                                                        </span>
                                                    )}
                                                </div>
                                            </td>
                                            <td className="px-4 py-3 align-top">
                                                {row.actual_source === "relay" ? (
                                                    <div>
                                                        <span className="inline-flex items-center gap-1 rounded-full bg-emerald-500/15 px-2 py-0.5 font-medium text-emerald-700 dark:text-emerald-300">
                                                            <ArrowRight className="h-3 w-3" />
                                                            经由 {row.actual_relay_name}
                                                        </span>
                                                        <div className="mt-0.5 font-mono text-[11px] text-muted-foreground">
                                                            {row.connecting_ip}
                                                        </div>
                                                    </div>
                                                ) : row.actual_source === "direct" ? (
                                                    <div>
                                                        <span className="inline-flex rounded-full bg-muted px-2 py-0.5 text-muted-foreground">
                                                            直连母鸡
                                                        </span>
                                                        {mismatchFallback && (
                                                            <span className="ml-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] text-amber-700 dark:text-amber-300">
                                                                可能已走保底
                                                            </span>
                                                        )}
                                                        <div className="mt-0.5 font-mono text-[11px] text-muted-foreground">
                                                            {row.connecting_ip}
                                                        </div>
                                                    </div>
                                                ) : (
                                                    <span className="text-muted-foreground">离线</span>
                                                )}
                                            </td>
                                            <td className="px-4 py-3 align-top">
                                                {row.is_relay_node ? (
                                                    <span className="inline-flex rounded border border-dashed px-2 py-1 text-[11px] text-muted-foreground">
                                                        中转节点（固定直连防环路）
                                                    </span>
                                                ) : isWin ? (
                                                    <span className="text-muted-foreground">
                                                        Windows 暂不支持自动切换
                                                    </span>
                                                ) : (
                                                    <select
                                                        aria-label={`${row.server_name} 目标路线`}
                                                        value={selected ?? ""}
                                                        disabled={busy || row.status === "switching"}
                                                        onChange={(e) => {
                                                            const v = e.target.value
                                                            setDraftTargets((prev) => ({
                                                                ...prev,
                                                                [row.server_id]: v ? Number(v) : null,
                                                            }))
                                                        }}
                                                        className="h-8 max-w-[230px] rounded-md border border-input bg-background px-2 text-xs focus:outline-none focus:ring-2 focus:ring-ring"
                                                    >
                                                        <option value="">直连母鸡（默认）</option>
                                                        {(overview?.nodes ?? []).map((n) => (
                                                            <option
                                                                key={n.id}
                                                                value={n.id}
                                                                disabled={n.status !== "active" && n.id !== row.relay_node_id}
                                                            >
                                                                #{getServerSeq(serverSeqMap, n.server_id)}{" "}
                                                                {n.server_name} (:{n.listen_port} ·{" "}
                                                                {n.mode === "tls" ? "TLS" : "TCP+UDP"})
                                                                {n.status !== "active" ? " [未运行]" : ""}
                                                            </option>
                                                        ))}
                                                    </select>
                                                )}
                                            </td>
                                            <td className="max-w-[240px] px-4 py-3 align-top">
                                                <span
                                                    className={`inline-flex items-center gap-1 rounded-full px-2 py-0.5 font-medium ${st.cls}`}
                                                >
                                                    <StIcon
                                                        className={`h-3 w-3 ${st.spin ? "animate-spin" : ""}`}
                                                    />
                                                    {st.label}
                                                </span>
                                                {row.last_message && (
                                                    <div
                                                        className="mt-1 truncate text-[11px] text-muted-foreground"
                                                        title={row.last_message}
                                                    >
                                                        {row.last_message}
                                                    </div>
                                                )}
                                            </td>
                                            <td className="px-4 py-3 text-right align-top">
                                                {!row.is_relay_node && !isWin && (
                                                    <div className="flex flex-wrap items-center justify-end gap-1.5">
                                                        <Button
                                                            size="sm"
                                                            variant={changed ? "default" : "outline"}
                                                            className="h-7 px-2.5 text-xs"
                                                            disabled={
                                                                busy ||
                                                                row.status === "switching" ||
                                                                (!changed &&
                                                                    row.status !== "error" &&
                                                                    row.status !== "rolled_back" &&
                                                                    row.status !== "pending")
                                                            }
                                                            onClick={() =>
                                                                void handleApplyRoute(row, selected ?? null)
                                                            }
                                                        >
                                                            {busy ? (
                                                                <Loader2 className="h-3 w-3 animate-spin" />
                                                            ) : row.online && !row.udp_only ? (
                                                                "应用"
                                                            ) : (
                                                                "排队应用"
                                                            )}
                                                        </Button>
                                                        {row.relay_node_id !== null && (
                                                            <Button
                                                                size="sm"
                                                                variant="outline"
                                                                className="h-7 px-2 text-xs"
                                                                disabled={busy || row.status === "switching"}
                                                                onClick={() => void handleApplyRoute(row, null)}
                                                            >
                                                                切回直连
                                                            </Button>
                                                        )}
                                                        <Button
                                                            size="sm"
                                                            variant="ghost"
                                                            className="h-7 px-2 text-xs"
                                                            title="生成手动 SSH 切换命令（适合当前离线机器）"
                                                            onClick={() => void handleOpenManualScript(row)}
                                                        >
                                                            <Terminal className="mr-1 h-3.5 w-3.5" />
                                                            手动命令
                                                        </Button>
                                                        {(row.status === "pending" ||
                                                            row.status === "error" ||
                                                            row.status === "rolled_back") && (
                                                            <Button
                                                                size="sm"
                                                                variant="ghost"
                                                                className="h-7 px-1.5 text-xs text-muted-foreground hover:text-destructive"
                                                                title="清除排队/状态记录（不改动机器配置）"
                                                                disabled={busy}
                                                                onClick={() => void handleClearRoute(row)}
                                                            >
                                                                <X className="h-3.5 w-3.5" />
                                                            </Button>
                                                        )}
                                                    </div>
                                                )}
                                            </td>
                                        </tr>
                                    )
                                })}
                                {filteredRoutes.length === 0 && (
                                    <tr>
                                        <td
                                            colSpan={5}
                                            className="px-4 py-8 text-center text-muted-foreground"
                                        >
                                            没有匹配的服务器
                                        </td>
                                    </tr>
                                )}
                            </tbody>
                        </table>
                    </div>
                </Card>

                <p className="text-xs text-muted-foreground">
                    提示：① 中转机若带云厂商外层安全组，需同步在云后台放行监听端口；② TLS 加密模式会自动在中转机{" "}
                    <code className="rounded bg-muted px-1">/opt/nezha/relay</code>{" "}
                    生成自签证书，并让被控机以{" "}
                    <code className="rounded bg-muted px-1">tls=true / insecure_tls=true</code>{" "}
                    连接以绕开明文拦截；③ 走中转期间请勿把被控机密钥改错，避免 WAF 按来源 IP 封禁中转机。
                </p>
            </section>

            {/* Create / Edit Relay Node Dialog */}
            <dialog
                ref={nodeDialogRef}
                onClose={() => setNodeDialogOpen(false)}
                onClick={(e) => {
                    if (e.target === nodeDialogRef.current) setNodeDialogOpen(false)
                }}
                className="fixed inset-0 m-auto w-[calc(100%-2rem)] max-w-lg rounded-xl border bg-background p-0 text-foreground shadow-2xl backdrop:bg-black/55 backdrop:backdrop-blur-xs"
            >
                <form onSubmit={(e) => void handleSaveNode(e, true)} className="flex flex-col">
                    <div className="flex items-center justify-between border-b px-5 py-4">
                        <h3 className="text-base font-semibold">
                            {editingNode ? "编辑中转节点" : "添加中转节点"}
                        </h3>
                        <button
                            type="button"
                            onClick={() => setNodeDialogOpen(false)}
                            className="rounded p-1 text-muted-foreground hover:bg-muted"
                            aria-label="关闭"
                        >
                            <X className="h-4 w-4" />
                        </button>
                    </div>
                    <div className="space-y-4 px-5 py-4 text-sm">
                        <div className="space-y-1.5">
                            <Label htmlFor="relay-server">选择服务器</Label>
                            <select
                                id="relay-server"
                                value={formServerId}
                                disabled={Boolean(editingNode)}
                                onChange={(e) => handleSelectCandidate(Number(e.target.value))}
                                className="h-9 w-full rounded-md border border-input bg-background px-3 text-sm focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-60"
                            >
                                {eligibleRelayCandidates.length === 0 && (
                                    <option value={0}>暂无可用 Linux 服务器</option>
                                )}
                                {eligibleRelayCandidates.map((r) => (
                                    <option key={r.server_id} value={r.server_id}>
                                        #{getServerSeq(serverSeqMap, r.server_id)} {r.server_name} (
                                        {r.online ? "在线" : "离线"} ·{" "}
                                        {r.agent_version || "未知"})
                                    </option>
                                ))}
                            </select>
                            {selectedCandidate && !selectedCandidate.supports_fallback && (
                                <p className="text-xs text-amber-600 dark:text-amber-400">
                                    提示：该机 Agent 版本为 {selectedCandidate.agent_version || "未知"}
                                    ，需要先升级到 {overview?.min_relay_agent_version}+ 才能部署启动（可先点「仅保存」）。
                                </p>
                            )}
                        </div>

                        <div className="grid grid-cols-3 gap-3">
                            <div className="col-span-2 space-y-1.5">
                                <Label htmlFor="relay-host">对外连接地址（IP 或域名）</Label>
                                <Input
                                    id="relay-host"
                                    value={formHost}
                                    onChange={(e) => setFormHost(e.target.value)}
                                    placeholder="例如 1.2.3.4 或 relay.example.com"
                                    required
                                />
                            </div>
                            <div className="space-y-1.5">
                                <Label htmlFor="relay-port">监听端口</Label>
                                <Input
                                    id="relay-port"
                                    type="number"
                                    min={1}
                                    max={65535}
                                    value={formPort}
                                    onChange={(e) => setFormPort(e.target.value)}
                                    required
                                />
                            </div>
                        </div>

                        <div className="space-y-1.5">
                            <Label htmlFor="relay-mode">传输模式</Label>
                            <select
                                id="relay-mode"
                                value={formMode}
                                onChange={(e) => setFormMode(e.target.value as RelayMode)}
                                className="h-9 w-full rounded-md border border-input bg-background px-3 text-sm focus:outline-none focus:ring-2 focus:ring-ring"
                            >
                                <option value="tcp+udp">
                                    TCP + UDP 直通（推荐：同时转发 gRPC 与 65B UDP 心跳）
                                </option>
                                <option value="tls">
                                    TLS 加密（自签证书终结 TLS：防游戏云高防/明文 DPI 掐断，仅 TCP）
                                </option>
                            </select>
                        </div>

                        <div className="space-y-1.5">
                            <Label htmlFor="relay-upstream">上游探针母鸡地址</Label>
                            <Input
                                id="relay-upstream"
                                value={formUpstream}
                                onChange={(e) => setFormUpstream(e.target.value)}
                                placeholder="例如 154.16.27.244:20070"
                                required
                            />
                        </div>
                    </div>
                    <div className="flex items-center justify-end gap-2 border-t px-5 py-3">
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={() => setNodeDialogOpen(false)}
                        >
                            取消
                        </Button>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            disabled={savingNode || !formServerId}
                            onClick={(e) => void handleSaveNode(e, false)}
                        >
                            仅保存
                        </Button>
                        <Button
                            type="submit"
                            size="sm"
                            disabled={
                                savingNode ||
                                !formServerId ||
                                !selectedCandidate?.online ||
                                !selectedCandidate?.supports_fallback
                            }
                        >
                            {savingNode && <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />}
                            保存并立即部署
                        </Button>
                    </div>
                </form>
            </dialog>

            {/* Manual SSH Script Dialog */}
            <dialog
                ref={scriptDialogRef}
                onClose={() => setManualScript(null)}
                onClick={(e) => {
                    if (e.target === scriptDialogRef.current) setManualScript(null)
                }}
                className="fixed inset-0 m-auto w-[calc(100%-2rem)] max-w-2xl rounded-xl border bg-background p-0 text-foreground shadow-2xl backdrop:bg-black/55 backdrop:backdrop-blur-xs"
            >
                {manualScript && (
                    <div className="flex flex-col">
                        <div className="flex items-center justify-between border-b px-5 py-4">
                            <div>
                                <h3 className="text-base font-semibold">
                                    手动切换命令 — {scriptServerName}
                                </h3>
                                <p className="mt-0.5 text-xs text-muted-foreground">
                                    目标：{manualScript.summary}
                                </p>
                            </div>
                            <button
                                type="button"
                                onClick={() => setManualScript(null)}
                                className="rounded p-1 text-muted-foreground hover:bg-muted"
                                aria-label="关闭"
                            >
                                <X className="h-4 w-4" />
                            </button>
                        </div>
                        <div className="space-y-3 px-5 py-4">
                            <p className="text-xs text-muted-foreground">
                                适用于当前离线、无法远程下发的节点。以 root 身份直接粘贴到该机 SSH
                                执行即可（会先做 3 秒连通性预检并自动备份原{" "}
                                <code className="rounded bg-muted px-1">config.yml.relay.bak</code>）。
                            </p>
                            <pre className="max-h-72 overflow-auto rounded-lg border bg-muted/50 p-3 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all">
                                {manualScript.script}
                            </pre>
                        </div>
                        <div className="flex items-center justify-end gap-2 border-t px-5 py-3">
                            <Button
                                size="sm"
                                variant="outline"
                                onClick={() => {
                                    copy(manualScript.script)
                                    toast.success("已复制到剪贴板")
                                }}
                            >
                                <Copy className="mr-1.5 h-3.5 w-3.5" />
                                复制命令
                            </Button>
                            <Button size="sm" onClick={() => setManualScript(null)}>
                                关闭
                            </Button>
                        </div>
                    </div>
                )}
            </dialog>
        </div>
    )
}

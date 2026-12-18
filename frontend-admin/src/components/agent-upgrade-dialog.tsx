import {
    AgentUpgradeJob,
    AgentUpgradeRelease,
    AgentUpgradeServerResult,
    AgentUpgradeStatus,
    getAgentUpgradeJob,
    getLatestAgentUpgradeRelease,
    startBatchAgentUpgrade,
} from "@/api/agent-upgrade"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { IconButton } from "@/components/xui/icon-button"
import { buildServerSeqMap, formatServerIdHint, getServerSeq } from "@/lib/server-seq"
import { ModelServer } from "@/types"
import {
    CheckCircle2,
    Clock,
    ExternalLink,
    Loader2,
    RefreshCw,
    SkipForward,
    WifiOff,
    X,
    XCircle,
} from "lucide-react"
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react"
import { toast } from "sonner"

interface AgentUpgradeDialogProps {
    servers: ModelServer[]
    selectedIds: number[]
    onComplete?: () => void
}

const ONLINE_WINDOW_MS = 90_000

function isServerOnline(server: ModelServer, nowMs: number): boolean {
    if (!server.last_active) return false
    const ts = Date.parse(server.last_active)
    if (Number.isNaN(ts) || ts <= 0) return false
    return nowMs - ts < ONLINE_WINDOW_MS
}

function statusMeta(status: AgentUpgradeStatus): { label: string; className: string } {
    switch (status) {
        case "updated":
            return {
                label: "升级成功",
                className: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
            }
        case "skipped":
            return {
                label: "已是最新",
                className: "bg-muted text-muted-foreground",
            }
        case "dispatched":
            return {
                label: "已触发重启",
                className: "bg-sky-500/15 text-sky-700 dark:text-sky-300",
            }
        case "running":
            return {
                label: "下载校验中",
                className: "bg-primary/15 text-primary",
            }
        case "verifying":
            return {
                label: "重启等待重连",
                className: "bg-amber-500/15 text-amber-700 dark:text-amber-300",
            }
        case "offline":
            return {
                label: "离线",
                className: "bg-muted text-muted-foreground",
            }
        case "failed":
            return {
                label: "失败",
                className: "bg-destructive/15 text-destructive",
            }
        default:
            return {
                label: "排队中",
                className: "bg-muted text-muted-foreground",
            }
    }
}

function StatusIcon({ status }: { status: AgentUpgradeStatus }) {
    switch (status) {
        case "updated":
            return <CheckCircle2 className="h-3.5 w-3.5" />
        case "failed":
            return <XCircle className="h-3.5 w-3.5" />
        case "offline":
            return <WifiOff className="h-3.5 w-3.5" />
        case "skipped":
            return <SkipForward className="h-3.5 w-3.5" />
        case "running":
        case "verifying":
            return <Loader2 className="h-3.5 w-3.5 animate-spin" />
        default:
            return <Clock className="h-3.5 w-3.5" />
    }
}

export function AgentUpgradeDialog({ servers, selectedIds, onComplete }: AgentUpgradeDialogProps) {
    const dialogRef = useRef<HTMLDialogElement>(null)
    const titleId = useId()
    const serverSeqMap = useMemo(() => buildServerSeqMap(servers), [servers])

    const [open, setOpen] = useState(false)
    const [nowMs, setNowMs] = useState(() => Date.now())

    const [release, setRelease] = useState<AgentUpgradeRelease | null>(null)
    const [loadingRelease, setLoadingRelease] = useState(false)
    const [releaseError, setReleaseError] = useState("")

    const [checkedIds, setCheckedIds] = useState<Set<number>>(() => new Set())
    const [usePanelProxy, setUsePanelProxy] = useState(true)
    const [forceReinstall, setForceReinstall] = useState(false)
    const [showAdvanced, setShowAdvanced] = useState(false)
    const [customTag, setCustomTag] = useState("")
    const [mirrorPrefix, setMirrorPrefix] = useState("")

    const [starting, setStarting] = useState(false)
    const [job, setJob] = useState<AgentUpgradeJob | null>(null)

    const running = Boolean(job && !job.done) || starting

    const fetchRelease = useCallback(
        async (refresh = false, tagOverride?: string) => {
            setLoadingRelease(true)
            setReleaseError("")
            try {
                const rel = await getLatestAgentUpgradeRelease({
                    tag: (tagOverride ?? customTag).trim() || undefined,
                    mirror_prefix: mirrorPrefix.trim() || undefined,
                    refresh,
                })
                setRelease(rel)
                return rel
            } catch (e: unknown) {
                const msg = e instanceof Error ? e.message : "获取最新版本失败"
                setReleaseError(msg)
                setRelease(null)
                return null
            } finally {
                setLoadingRelease(false)
            }
        },
        [customTag, mirrorPrefix],
    )

    const selectOutdatedOnline = useCallback(
        (rel: AgentUpgradeRelease | null, ts: number) => {
            const next = new Set<number>()
            for (const s of servers) {
                if (!isServerOnline(s, ts) || s.udp_only) continue
                const ver = s.host?.version || ""
                if (!rel || ver !== rel.version) {
                    next.add(s.id)
                }
            }
            setCheckedIds(next)
        },
        [servers],
    )

    const handleOpen = async () => {
        const ts = Date.now()
        setNowMs(ts)
        setOpen(true)
        const dialog = dialogRef.current
        if (dialog && !dialog.open) {
            dialog.showModal()
        }
        if (selectedIds.length > 0) {
            setCheckedIds(new Set(selectedIds))
        }
        const rel = await fetchRelease(false)
        if (selectedIds.length === 0) {
            selectOutdatedOnline(rel, ts)
        }
    }

    const handleClose = () => {
        const dialog = dialogRef.current
        if (dialog?.open) {
            dialog.close()
        }
    }

    useEffect(() => {
        const dialog = dialogRef.current
        if (!dialog) return
        const onClose = () => {
            // Reset returnValue so Esc/dismissal never leaks a prior button value.
            dialog.returnValue = ""
            setOpen(false)
        }
        dialog.addEventListener("close", onClose)
        return () => dialog.removeEventListener("close", onClose)
    }, [])

    useEffect(() => {
        if (!job || job.done) return
        let cancelled = false
        const timer = window.setInterval(async () => {
            try {
                const latest = await getAgentUpgradeJob(job.id)
                if (cancelled) return
                setJob(latest)
                if (latest.done) {
                    const updated = latest.results.filter((r) => r.status === "updated").length
                    const dispatched = latest.results.filter((r) => r.status === "dispatched").length
                    const failed = latest.results.filter((r) => r.status === "failed").length
                    toast.success(
                        dispatched > 0
                            ? `批量更新完成：成功 ${updated} 台，待重启确认 ${dispatched} 台，失败 ${failed} 台`
                            : `批量更新完成：成功 ${updated} 台，失败 ${failed} 台`,
                    )
                    onComplete?.()
                }
            } catch (e: unknown) {
                if (!cancelled) {
                    console.error("poll agent upgrade job:", e)
                }
            }
        }, 1500)
        return () => {
            cancelled = true
            window.clearInterval(timer)
        }
    }, [job, onComplete])

    const versionSummary = useMemo(() => {
        const counts = new Map<string, number>()
        for (const s of servers) {
            const v = s.host?.version || "未知"
            counts.set(v, (counts.get(v) || 0) + 1)
        }
        return Array.from(counts.entries()).sort((a, b) => b[1] - a[1])
    }, [servers])

    const resultByServerId = useMemo(() => {
        const map = new Map<number, AgentUpgradeServerResult>()
        if (job) {
            for (const r of job.results) {
                map.set(r.server_id, r)
            }
        }
        return map
    }, [job])

    const toggleServer = (id: number, checked: boolean) => {
        setCheckedIds((prev) => {
            const next = new Set(prev)
            if (checked) next.add(id)
            else next.delete(id)
            return next
        })
    }

    const handleStartUpgrade = async () => {
        const ids = Array.from(checkedIds)
        if (ids.length === 0) {
            toast.error("请至少选择一台服务器")
            return
        }
        setStarting(true)
        try {
            const started = await startBatchAgentUpgrade({
                server_ids: ids,
                tag: customTag.trim() || undefined,
                use_panel_proxy: usePanelProxy,
                mirror_prefix: mirrorPrefix.trim() || undefined,
                force: forceReinstall,
            })
            setJob(started)
            toast.info(`已启动 ${ids.length} 台节点的 Agent 更新任务 (${started.tag})`)
        } catch (e: unknown) {
            toast.error(e instanceof Error ? e.message : "启动更新任务失败")
        } finally {
            setStarting(false)
        }
    }

    const proxyId = useId()
    const forceId = useId()
    const tagId = useId()
    const mirrorId = useId()

    return (
        <>
            <IconButton
                icon="update"
                title="一键更新魔改版 Agent"
                aria-label="一键更新魔改版 Agent"
                onClick={handleOpen}
            />
            <dialog
                ref={dialogRef}
                aria-labelledby={titleId}
                {...({ closedby: running ? "closerequest" : "any" } as Record<string, string>)}
                className="m-auto w-[min(94vw,46rem)] max-h-[88vh] flex-col rounded-xl border bg-background p-0 text-foreground shadow-2xl backdrop:bg-black/60 backdrop:backdrop-blur-[2px] open:flex"
            >
                {open && (
                    <>
                        <div className="flex items-start justify-between gap-3 border-b px-5 py-4">
                            <div className="space-y-1">
                                <h1 id={titleId} className="text-base font-semibold leading-tight">
                                    一键更新被控端 Agent
                                </h1>
                                <p className="text-xs text-muted-foreground">
                                    从 <code>JohnMuyuan/nezha-custom</code> 拉取带 SHA256 校验的魔改二进制，自动兼容 systemd 与 Alpine OpenRC，重启失败自动回滚。
                                </p>
                            </div>
                            <button
                                type="button"
                                onClick={handleClose}
                                aria-label="关闭弹窗"
                                className="rounded-md p-1.5 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                            >
                                <X className="h-4 w-4" />
                            </button>
                        </div>

                        <div className="flex-1 space-y-4 overflow-y-auto px-5 py-4">
                            {/* Release summary */}
                            <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/25 px-3.5 py-2.5 text-xs">
                                <div className="space-y-1">
                                    <div className="flex flex-wrap items-center gap-2">
                                        <span className="text-muted-foreground">目标 Release：</span>
                                        {loadingRelease ? (
                                            <span className="inline-flex items-center gap-1 font-medium">
                                                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                                                检查中...
                                            </span>
                                        ) : release ? (
                                            <>
                                                <span className="rounded bg-primary/15 px-2 py-0.5 font-mono font-semibold text-primary">
                                                    {release.tag}
                                                </span>
                                                <span className="text-muted-foreground">
                                                    ({Object.keys(release.assets).sort().join(" / ")})
                                                </span>
                                                {release.html_url && (
                                                    <a
                                                        href={release.html_url}
                                                        target="_blank"
                                                        rel="noopener noreferrer"
                                                        className="inline-flex items-center gap-0.5 text-primary hover:underline"
                                                    >
                                                        详情
                                                        <ExternalLink className="h-3 w-3" />
                                                    </a>
                                                )}
                                            </>
                                        ) : (
                                            <span className="text-destructive">
                                                {releaseError || "未获取到 Release"}
                                            </span>
                                        )}
                                    </div>
                                    <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
                                        <span>当前分布：</span>
                                        {versionSummary.map(([ver, cnt]) => (
                                            <span
                                                key={ver}
                                                className="rounded border bg-background px-1.5 py-0.5 font-mono"
                                            >
                                                {ver} ×{cnt}
                                            </span>
                                        ))}
                                    </div>
                                </div>
                                <Button
                                    type="button"
                                    size="sm"
                                    variant="outline"
                                    disabled={loadingRelease || running}
                                    onClick={() => void fetchRelease(true)}
                                    className="h-8 gap-1 text-xs"
                                >
                                    <RefreshCw className={`h-3.5 w-3.5 ${loadingRelease ? "animate-spin" : ""}`} />
                                    刷新
                                </Button>
                            </div>

                            {/* Options */}
                            <div className="space-y-2.5">
                                <div className="flex flex-wrap items-center gap-4">
                                    <div className="flex items-center gap-2">
                                        <Checkbox
                                            id={proxyId}
                                            checked={usePanelProxy}
                                            disabled={running}
                                            onCheckedChange={(v) => setUsePanelProxy(Boolean(v))}
                                        />
                                        <Label htmlFor={proxyId} className="cursor-pointer text-xs">
                                            通过面板中转下载（推荐，国内节点免直连 GitHub，仅缓存一次到磁盘）
                                        </Label>
                                    </div>
                                    <div className="flex items-center gap-2">
                                        <Checkbox
                                            id={forceId}
                                            checked={forceReinstall}
                                            disabled={running}
                                            onCheckedChange={(v) => setForceReinstall(Boolean(v))}
                                        />
                                        <Label htmlFor={forceId} className="cursor-pointer text-xs">
                                            强制重装已是目标版本的节点
                                        </Label>
                                    </div>
                                </div>

                                <button
                                    type="button"
                                    onClick={() => setShowAdvanced((v) => !v)}
                                    className="text-xs text-muted-foreground underline-offset-4 hover:text-foreground hover:underline"
                                >
                                    {showAdvanced ? "收起高级选项" : "高级选项（指定 Tag / GitHub 加速前缀）"}
                                </button>

                                {showAdvanced && (
                                    <div className="grid grid-cols-1 gap-3 rounded-lg border bg-muted/15 p-3 sm:grid-cols-2">
                                        <div className="space-y-1">
                                            <Label htmlFor={tagId} className="text-xs">
                                                指定 Release Tag（留空用最新）
                                            </Label>
                                            <Input
                                                id={tagId}
                                                value={customTag}
                                                disabled={running}
                                                placeholder="例如 agent-v2.12.0-custom.1"
                                                onChange={(e) => setCustomTag(e.target.value)}
                                                className="h-8 font-mono text-xs"
                                            />
                                        </div>
                                        <div className="space-y-1">
                                            <Label htmlFor={mirrorId} className="text-xs">
                                                可选 GitHub 下载加速前缀
                                            </Label>
                                            <Input
                                                id={mirrorId}
                                                value={mirrorPrefix}
                                                disabled={running}
                                                placeholder="例如 https://ghfast.top/"
                                                onChange={(e) => setMirrorPrefix(e.target.value)}
                                                className="h-8 font-mono text-xs"
                                            />
                                        </div>
                                    </div>
                                )}
                            </div>

                            {/* Server selection & live status */}
                            <div className="space-y-2">
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <span className="text-xs font-medium">
                                        选择节点（已选 {checkedIds.size} / {servers.length}）
                                    </span>
                                    <div className="flex flex-wrap gap-1.5">
                                        <Button
                                            type="button"
                                            size="sm"
                                            variant="secondary"
                                            disabled={running}
                                            onClick={() => selectOutdatedOnline(release, nowMs)}
                                            className="h-7 px-2.5 text-xs"
                                        >
                                            全选待更新在线机
                                        </Button>
                                        <Button
                                            type="button"
                                            size="sm"
                                            variant="ghost"
                                            disabled={running}
                                            onClick={() => setCheckedIds(new Set())}
                                            className="h-7 px-2 text-xs"
                                        >
                                            清空
                                        </Button>
                                    </div>
                                </div>

                                <div className="max-h-72 divide-y overflow-y-auto rounded-lg border">
                                    {servers.map((s) => {
                                        const online = isServerOnline(s, nowMs)
                                        const ver = s.host?.version || "未知"
                                        const isLatest = Boolean(release && ver === release.version)
                                        const res = resultByServerId.get(s.id)
                                        const meta = res ? statusMeta(res.status) : null
                                        return (
                                            <label
                                                key={s.id}
                                                className="flex cursor-pointer items-center justify-between gap-3 px-3 py-2 text-xs hover:bg-muted/35"
                                            >
                                                <div className="flex min-w-0 items-center gap-2.5">
                                                    <Checkbox
                                                        checked={checkedIds.has(s.id)}
                                                        disabled={running}
                                                        onCheckedChange={(v) => toggleServer(s.id, Boolean(v))}
                                                    />
                                                    <div className="min-w-0">
                                                        <div className="flex flex-wrap items-center gap-1.5 font-medium">
                                                            <span
                                                                className="font-mono tabular-nums text-muted-foreground"
                                                                title={formatServerIdHint(s.id)}
                                                            >
                                                                #{getServerSeq(serverSeqMap, s.id)}
                                                            </span>
                                                            <span className="truncate">{s.name}</span>
                                                            {!online && (
                                                                <span className="rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                                                    离线
                                                                </span>
                                                            )}
                                                            {online && s.udp_only && (
                                                                <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] text-amber-700 dark:text-amber-300">
                                                                    UDP保活(TCP断开)
                                                                </span>
                                                            )}
                                                        </div>
                                                        <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                                                            <span>
                                                                {s.host?.platform || "-"} / {s.host?.arch || "-"}
                                                            </span>
                                                            <span
                                                                className={`font-mono ${isLatest ? "text-emerald-600 dark:text-emerald-400" : ""}`}
                                                            >
                                                                v{ver}
                                                                {res?.new_version && res.new_version !== ver
                                                                    ? ` → v${res.new_version}`
                                                                    : ""}
                                                            </span>
                                                        </div>
                                                        {res?.message && (
                                                            <div className="mt-0.5 break-all text-[11px] text-muted-foreground">
                                                                {res.message}
                                                            </div>
                                                        )}
                                                    </div>
                                                </div>
                                                {meta && res && (
                                                    <span
                                                        className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${meta.className}`}
                                                    >
                                                        <StatusIcon status={res.status} />
                                                        {meta.label}
                                                    </span>
                                                )}
                                            </label>
                                        )
                                    })}
                                </div>
                            </div>
                        </div>

                        <div className="flex items-center justify-between gap-3 border-t px-5 py-3">
                            <span className="text-[11px] text-muted-foreground">
                                {job
                                    ? job.done
                                        ? `任务完成 · 目标 ${job.tag}`
                                        : `后台并发更新中（每批 4 台），关闭窗口不会中断任务`
                                    : "提示：已关闭 disable_command_execute 才支持远程更新"}
                            </span>
                            <div className="flex items-center gap-2">
                                <Button type="button" variant="outline" size="sm" onClick={handleClose}>
                                    {running ? "后台运行" : "关闭"}
                                </Button>
                                <Button
                                    type="button"
                                    size="sm"
                                    autoFocus
                                    disabled={running || checkedIds.size === 0 || (!release && !customTag.trim())}
                                    onClick={() => void handleStartUpgrade()}
                                    className="gap-1.5"
                                >
                                    {running && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
                                    开始更新 ({checkedIds.size})
                                </Button>
                            </div>
                        </div>
                    </>
                )}
            </dialog>
        </>
    )
}

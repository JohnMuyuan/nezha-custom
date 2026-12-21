import {
    HAFallbackPushResult,
    HAStandbyBootstrapGuide,
    HAStatusView,
    HAWitnessRecordView,
    getHAStatus,
    getStandbyBootstrapGuide,
    pushHAFallbackPool,
    testHAWitnessServer,
    triggerHASelfCheckNow,
    triggerStandbySyncNow,
    updateHAConfig,
} from "@/api/ha"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import copy from "copy-to-clipboard"
import {
    Activity,
    AlertTriangle,
    CheckCircle2,
    ChevronDown,
    ChevronUp,
    Copy,
    Loader2,
    RefreshCw,
    Send,
    Settings2,
    Shield,
    ShieldAlert,
    X,
} from "lucide-react"
import { useCallback, useEffect, useState } from "react"
import { toast } from "sonner"

function fmtTime(iso?: string): string {
    if (!iso) return "尚未执行"
    const d = new Date(iso)
    if (Number.isNaN(d.getTime())) return iso
    return d.toLocaleString("zh-CN", { hour12: false })
}

function errMsg(err: unknown): string {
    if (err instanceof Error && err.message) return err.message
    return String(err || "操作失败")
}

export function HAControlPanel() {
    const [status, setStatus] = useState<HAStatusView | null>(null)
    const [loading, setLoading] = useState(true)
    const [expanded, setExpanded] = useState(false)

    const [saving, setSaving] = useState(false)
    const [syncing, setSyncing] = useState(false)
    const [checking, setChecking] = useState(false)
    const [pushing, setPushing] = useState(false)
    const [pushResult, setPushResult] = useState<HAFallbackPushResult | null>(null)
    const [bootstrap, setBootstrap] = useState<HAStandbyBootstrapGuide | null>(null)

    // Editable Primary HA form state
    const [standbySyncURL, setStandbySyncURL] = useState("")
    const [standbySyncToken, setStandbySyncToken] = useState("")
    const [standbySyncInterval, setStandbySyncInterval] = useState("15")
    const [standbyAgentEndpoint, setStandbyAgentEndpoint] = useState("")
    const [standbyAgentTLS, setStandbyAgentTLS] = useState(false)
    const [standbyAgentInsecure, setStandbyAgentInsecure] = useState(false)
    const [passkeyRPID, setPasskeyRPID] = useState("")
    const [disableSelfCheck, setDisableSelfCheck] = useState(false)
    const [selfCheckTargets, setSelfCheckTargets] = useState("")
    const [minOfflineCount, setMinOfflineCount] = useState("4")
    const [minOfflinePct, setMinOfflinePct] = useState("35")
    const [graceSec, setGraceSec] = useState("60")
    const [disableCrossWitness, setDisableCrossWitness] = useState(false)
    const [witnessServerIDsText, setWitnessServerIDsText] = useState("")
    const [witnessMinReachable, setWitnessMinReachable] = useState("1")
    const [witnessMaxProbers, setWitnessMaxProbers] = useState("3")
    const [witnessTimeoutSec, setWitnessTimeoutSec] = useState("8")
    const [witnessTestServerID, setWitnessTestServerID] = useState("")
    const [witnessTesting, setWitnessTesting] = useState(false)
    const [witnessTestResult, setWitnessTestResult] = useState<HAWitnessRecordView | null>(null)

    const hydrateForm = useCallback((view: HAStatusView) => {
        const c = view.config
        setStandbySyncURL(c.standby_sync_url || "")
        setStandbySyncToken("")
        setStandbySyncInterval(String(c.standby_sync_interval_min || 15))
        setStandbyAgentEndpoint(c.standby_agent_endpoint || "")
        setStandbyAgentTLS(Boolean(c.standby_agent_tls))
        setStandbyAgentInsecure(Boolean(c.standby_agent_insecure_tls))
        setPasskeyRPID(c.passkey_rp_id || "")
        setDisableSelfCheck(Boolean(c.disable_self_check))
        setSelfCheckTargets((c.self_check_targets || []).join(", "))
        setMinOfflineCount(String(c.storm_min_offline_count || 4))
        setMinOfflinePct(String(c.storm_min_offline_percent || 35))
        setGraceSec(String(c.storm_recovery_grace_sec || 60))
        setDisableCrossWitness(Boolean(c.disable_cross_witness))
        setWitnessServerIDsText((c.witness_server_ids || []).join(", "))
        setWitnessMinReachable(String(c.witness_min_reachable || 1))
        setWitnessMaxProbers(String(c.witness_max_probers || 3))
        setWitnessTimeoutSec(String(c.witness_probe_timeout_sec || 8))
    }, [])

    const loadStatus = useCallback(
        async (silent = false) => {
            if (!silent) setLoading(true)
            try {
                const data = await getHAStatus()
                setStatus(data)
                if (!silent) hydrateForm(data)
            } catch (err) {
                if (!silent) toast.error(`加载高可用状态失败：${errMsg(err)}`)
            } finally {
                if (!silent) setLoading(false)
            }
        },
        [hydrateForm],
    )

    useEffect(() => {
        void loadStatus(false)
    }, [loadStatus])

    const handleSave = async () => {
        setSaving(true)
        try {
            const targets = selfCheckTargets
                .split(/[\s,]+/)
                .map((s) => s.trim())
                .filter(Boolean)
            const witnessIDs = witnessServerIDsText
                .split(/[\s,]+/)
                .map((s) => Number(s.trim()))
                .filter((n) => Number.isInteger(n) && n > 0)
            const updated = await updateHAConfig({
                disable_self_check: disableSelfCheck,
                self_check_targets: targets,
                storm_min_offline_count: Number(minOfflineCount) || 4,
                storm_min_offline_percent: Number(minOfflinePct) || 35,
                storm_recovery_grace_sec: Number(graceSec) || 60,
                standby_sync_url: standbySyncURL.trim(),
                standby_sync_token: standbySyncToken.trim() || undefined,
                standby_sync_interval_min: Number(standbySyncInterval) || 15,
                standby_agent_endpoint: standbyAgentEndpoint.trim(),
                standby_agent_tls: standbyAgentTLS,
                standby_agent_insecure_tls: standbyAgentInsecure,
                passkey_rp_id: passkeyRPID.trim(),
                disable_cross_witness: disableCrossWitness,
                witness_server_ids: witnessIDs,
                witness_min_reachable: Number(witnessMinReachable) || 1,
                witness_max_probers: Number(witnessMaxProbers) || 3,
                witness_probe_timeout_sec: Number(witnessTimeoutSec) || 8,
            })
            setStatus(updated)
            hydrateForm(updated)
            toast.success("高可用与应急备胎配置已保存")
        } catch (err) {
            toast.error(`保存失败：${errMsg(err)}`)
        } finally {
            setSaving(false)
        }
    }

    const handleSelfCheck = async () => {
        setChecking(true)
        try {
            const updated = await triggerHASelfCheckNow()
            setStatus(updated)
            toast.success(
                updated.outbound_healthy
                    ? `母鸡公网出口正常 (${updated.outbound_passed}/${updated.outbound_total})`
                    : `母鸡公网出口异常 (${updated.outbound_passed}/${updated.outbound_total})`,
            )
        } catch (err) {
            toast.error(`自检失败：${errMsg(err)}`)
        } finally {
            setChecking(false)
        }
    }

    const handleSyncNow = async () => {
        setSyncing(true)
        try {
            const updated = await triggerStandbySyncNow()
            setStatus(updated)
            toast.success(updated.last_sync_message || "主备配置已同步")
        } catch (err) {
            toast.error(`主备同步失败：${errMsg(err)}`)
            await loadStatus(true)
        } finally {
            setSyncing(false)
        }
    }

    const handleOpenBootstrap = async () => {
        try {
            const guide = await getStandbyBootstrapGuide()
            setBootstrap(guide)
            await loadStatus(true)
        } catch (err) {
            toast.error(`生成备胎部署配置失败：${errMsg(err)}`)
        }
    }

    const handleWitnessTest = async () => {
        const sid = Number(witnessTestServerID.trim())
        if (!Number.isInteger(sid) || sid <= 0) {
            toast.error("请输入有效的目标服务器 ID（例如 26 或 37）")
            return
        }
        setWitnessTesting(true)
        try {
            const res = await testHAWitnessServer(sid)
            setWitnessTestResult(res)
            toast.success(res.summary || "交叉探测完成")
        } catch (err) {
            toast.error(`交叉探测失败：${errMsg(err)}`)
        } finally {
            setWitnessTesting(false)
        }
    }

    const handlePushFallbacks = async () => {
        if (
            !window.confirm(
                "确认向所有在线 Linux 节点下发多路备用池配置（fallback_servers：全部活跃中转 + 应急备胎面板）？不会修改各节点当前的主连接地址，下发后节点 Agent 将短暂重载一次。",
            )
        ) {
            return
        }
        setPushing(true)
        try {
            const res = await pushHAFallbackPool()
            setPushResult(res)
            toast.success(
                `容灾备用池下发完成：成功 ${res.succeeded}，跳过 ${res.skipped}，失败 ${res.failed}`,
            )
        } catch (err) {
            toast.error(`下发失败：${errMsg(err)}`)
        } finally {
            setPushing(false)
        }
    }

    if (loading && !status) {
        return null
    }
    if (!status) return null

    const isStandby = status.mode === "standby"
    const breakerBadge =
        status.breaker_state === "open"
            ? {
                  text: "已熔断（暂停单机离线告警）",
                  cls: "border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300",
              }
            : status.breaker_state === "grace"
              ? {
                    text: "恢复宽限期（等待小鸡重连）",
                    cls: "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300",
                }
              : {
                    text: "待命（正常）",
                    cls: "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
                }

    return (
        <section className="space-y-3">
            <Card>
                <CardHeader className="pb-3">
                    <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                        <div>
                            <CardTitle className="flex items-center gap-2 text-base">
                                {isStandby ? (
                                    <ShieldAlert className="h-4 w-4 text-amber-600 dark:text-amber-400" />
                                ) : (
                                    <Shield className="h-4 w-4 text-primary" />
                                )}
                                {isStandby
                                    ? "应急备胎模式（Standby）· 外部哨兵"
                                    : "高可用容灾 · 母鸡自检熔断与应急备胎同步"}
                            </CardTitle>
                            <CardDescription className="mt-1 text-xs">
                                {isStandby
                                    ? "已自动关闭常规告警、AI 巡检、定时任务与 TSDB 落盘，仅保留应急登录、Agent 逃生接入、Web 终端与文件管理。"
                                    : "母鸡自身断网或跨地区集体掉线时自动熔断防误报并冻结在线率；小鸡支持「主路 → 备用中转池 → 应急备胎母鸡」自动逃生与主路恢复自动回切。"}
                            </CardDescription>
                        </div>
                        <div className="flex flex-wrap items-center gap-2">
                            {!isStandby && (
                                <>
                                    <Button
                                        variant="outline"
                                        size="sm"
                                        onClick={handleSelfCheck}
                                        disabled={checking}
                                    >
                                        {checking ? (
                                            <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />
                                        ) : (
                                            <Activity className="mr-1.5 h-3.5 w-3.5" />
                                        )}
                                        立即自检
                                    </Button>
                                    <Button
                                        variant="outline"
                                        size="sm"
                                        onClick={handleSyncNow}
                                        disabled={syncing || !status.sync_configured}
                                        title={
                                            status.sync_configured
                                                ? "立即推送账号/Passkey/服务器清单到备胎面板"
                                                : "请先展开配置并填写备胎同步地址与共享密钥"
                                        }
                                    >
                                        {syncing ? (
                                            <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />
                                        ) : (
                                            <RefreshCw className="mr-1.5 h-3.5 w-3.5" />
                                        )}
                                        同步备胎
                                    </Button>
                                    <Button
                                        size="sm"
                                        onClick={handlePushFallbacks}
                                        disabled={pushing}
                                    >
                                        {pushing ? (
                                            <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />
                                        ) : (
                                            <Send className="mr-1.5 h-3.5 w-3.5" />
                                        )}
                                        一键下发多路备用池
                                    </Button>
                                    <Button
                                        variant="ghost"
                                        size="sm"
                                        onClick={() => setExpanded((v) => !v)}
                                    >
                                        <Settings2 className="mr-1 h-3.5 w-3.5" />
                                        {expanded ? "收起配置" : "高可用配置"}
                                        {expanded ? (
                                            <ChevronUp className="ml-1 h-3.5 w-3.5" />
                                        ) : (
                                            <ChevronDown className="ml-1 h-3.5 w-3.5" />
                                        )}
                                    </Button>
                                </>
                            )}
                        </div>
                    </div>
                </CardHeader>

                <CardContent className="space-y-4">
                    <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                        <div className="rounded-lg border bg-muted/20 p-3">
                            <div className="text-[11px] text-muted-foreground">运行角色</div>
                            <div className="mt-1 flex items-center gap-1.5 text-sm font-semibold">
                                {isStandby ? "应急备胎母鸡 (Standby)" : "主探针母鸡 (Primary)"}
                            </div>
                            <div className="mt-1 text-[11px] text-muted-foreground">
                                当前在线：{status.online_servers} / {status.total_servers} 台
                            </div>
                        </div>

                        {isStandby ? (
                            <div className="rounded-lg border bg-muted/20 p-3">
                                <div className="text-[11px] text-muted-foreground">主母鸡哨兵状态</div>
                                <div className="mt-1 text-sm font-semibold">
                                    {status.watchdog_state === "primary_down"
                                        ? `主母鸡失联（连续失败 ${status.primary_consecutive_fails} 次）`
                                        : status.watchdog_state === "healthy"
                                          ? "主母鸡正常在线"
                                          : "等待探测"}
                                </div>
                                <div className="mt-1 truncate text-[11px] text-muted-foreground">
                                    {status.primary_last_error ||
                                        `上次探测：${fmtTime(status.primary_last_check_at)}`}
                                </div>
                            </div>
                        ) : (
                            <div className="rounded-lg border bg-muted/20 p-3">
                                <div className="text-[11px] text-muted-foreground">母鸡公网出口自检</div>
                                <div className="mt-1 flex items-center gap-1.5 text-sm font-semibold">
                                    {status.outbound_healthy ? (
                                        <CheckCircle2 className="h-4 w-4 text-emerald-600" />
                                    ) : (
                                        <AlertTriangle className="h-4 w-4 text-red-600" />
                                    )}
                                    {status.config.disable_self_check
                                        ? "已禁用"
                                        : status.outbound_total > 0
                                          ? `${status.outbound_healthy ? "正常" : "异常"} (${status.outbound_passed}/${status.outbound_total})`
                                          : "待首次探测"}
                                </div>
                                <div className="mt-1 text-[11px] text-muted-foreground">
                                    上次自检：{fmtTime(status.outbound_last_check_at)}
                                </div>
                            </div>
                        )}

                        <div className="rounded-lg border bg-muted/20 p-3">
                            <div className="text-[11px] text-muted-foreground">风暴熔断与单机见证保护</div>
                            <div className="mt-1 flex flex-wrap items-center gap-1.5">
                                <span
                                    className={`inline-flex items-center rounded border px-1.5 py-0.5 text-xs font-medium ${breakerBadge.cls}`}
                                >
                                    {breakerBadge.text}
                                </span>
                                {!isStandby && (
                                    <span className="inline-flex items-center rounded border border-border bg-background px-1.5 py-0.5 text-[11px] text-muted-foreground">
                                        {status.witness_enabled
                                            ? status.witness_protected_count > 0
                                                ? `见证护航 ${status.witness_protected_count} 台`
                                                : `交叉见证就绪 (${status.config.witness_max_probers}节点)`
                                            : "交叉见证已关"}
                                    </span>
                                )}
                            </div>
                            <div className="mt-1 truncate text-[11px] text-muted-foreground">
                                {status.breaker_reason ||
                                    `熔断 ≥${status.config.storm_min_offline_count}台/${status.config.storm_min_offline_percent}% · 见证 ≥${status.config.witness_min_reachable}可达判活`}
                            </div>
                        </div>

                        <div className="rounded-lg border bg-muted/20 p-3">
                            <div className="text-[11px] text-muted-foreground">
                                {isStandby ? "最近接收主备同步" : "主 → 备热同步"}
                            </div>
                            <div className="mt-1 truncate text-sm font-semibold">
                                {status.last_sync_at
                                    ? status.last_sync_ok
                                        ? "同步正常"
                                        : "同步失败"
                                    : status.sync_configured
                                      ? "已配置（待同步）"
                                      : "未配置备胎"}
                            </div>
                            <div
                                className="mt-1 truncate text-[11px] text-muted-foreground"
                                title={status.last_sync_message || ""}
                            >
                                {status.last_sync_message ||
                                    (status.config.standby_agent_endpoint
                                        ? `逃生接入：${status.config.standby_agent_endpoint}`
                                        : "点击「高可用配置」接入 bak.nzzz.yp.fyi")}
                            </div>
                        </div>
                    </div>

                    {!isStandby &&
                        status.witness_records &&
                        status.witness_records.length > 0 && (
                            <div className="rounded-lg border border-amber-500/30 bg-amber-500/5 p-3 text-xs">
                                <div className="mb-1.5 font-semibold text-amber-800 dark:text-amber-300">
                                    单机多节点交叉见证仲裁记录
                                </div>
                                <div className="space-y-1">
                                    {status.witness_records.map((rec) => (
                                        <div
                                            key={rec.server_id}
                                            className="flex flex-wrap items-center justify-between gap-2 rounded border bg-background px-2.5 py-1.5"
                                        >
                                            <span className="font-medium">
                                                #{rec.server_id} {rec.server_name} ({rec.target_ip})
                                            </span>
                                            <span
                                                className={
                                                    rec.status === "alive_protected"
                                                        ? "text-emerald-700 dark:text-emerald-400"
                                                        : rec.status === "probing"
                                                          ? "text-sky-600 dark:text-sky-400"
                                                          : "text-destructive"
                                                }
                                            >
                                                {rec.summary || rec.status}
                                            </span>
                                        </div>
                                    ))}
                                </div>
                            </div>
                        )}

                    {!isStandby && expanded && (
                        <div className="space-y-4 rounded-lg border bg-muted/10 p-4">
                            <div className="grid gap-4 md:grid-cols-2">
                                <div className="space-y-3">
                                    <h3 className="text-sm font-semibold">应急备胎母鸡设置（Standby）</h3>
                                    <div className="space-y-1.5">
                                        <Label className="text-xs">备胎面板同步地址（HTTPS）</Label>
                                        <Input
                                            value={standbySyncURL}
                                            onChange={(e) => setStandbySyncURL(e.target.value)}
                                            placeholder="https://bak.nzzz.yp.fyi"
                                        />
                                    </div>
                                    <div className="space-y-1.5">
                                        <Label className="text-xs">备胎 Agent 逃生接入地址（主机:端口）</Label>
                                        <Input
                                            value={standbyAgentEndpoint}
                                            onChange={(e) => setStandbyAgentEndpoint(e.target.value)}
                                            placeholder="bak.nzzz.yp.fyi:20070"
                                        />
                                    </div>
                                    <div className="flex flex-wrap items-center gap-4 text-xs">
                                        <label className="flex cursor-pointer items-center gap-1.5">
                                            <input
                                                type="checkbox"
                                                checked={standbyAgentTLS}
                                                onChange={(e) => setStandbyAgentTLS(e.target.checked)}
                                            />
                                            备胎 Agent 启用 TLS
                                        </label>
                                        <label className="flex cursor-pointer items-center gap-1.5">
                                            <input
                                                type="checkbox"
                                                checked={standbyAgentInsecure}
                                                onChange={(e) =>
                                                    setStandbyAgentInsecure(e.target.checked)
                                                }
                                            />
                                            跳过备胎 TLS 证书校验
                                        </label>
                                    </div>
                                    <div className="grid grid-cols-2 gap-3">
                                        <div className="space-y-1.5">
                                            <Label className="text-xs">
                                                主备共享同步密钥（≥16位）
                                            </Label>
                                            <Input
                                                type="password"
                                                value={standbySyncToken}
                                                onChange={(e) => setStandbySyncToken(e.target.value)}
                                                placeholder={
                                                    status.config.has_standby_sync_token
                                                        ? `已配置 (${status.config.standby_sync_token_masked})，留空不变`
                                                        : "留空则点击生成部署配置自动创建"
                                                }
                                            />
                                        </div>
                                        <div className="space-y-1.5">
                                            <Label className="text-xs">自动同步周期（分钟）</Label>
                                            <Input
                                                type="number"
                                                min={1}
                                                max={1440}
                                                value={standbySyncInterval}
                                                onChange={(e) => setStandbySyncInterval(e.target.value)}
                                            />
                                        </div>
                                    </div>
                                    <div className="space-y-1.5">
                                        <Label className="text-xs">
                                            Passkey 共享 RP ID（填主域名可跨子域名免重绑）
                                        </Label>
                                        <Input
                                            value={passkeyRPID}
                                            onChange={(e) => setPasskeyRPID(e.target.value)}
                                            placeholder="nzzz.yp.fyi"
                                        />
                                    </div>
                                </div>

                                <div className="space-y-3">
                                    <h3 className="text-sm font-semibold">母鸡自检与告警风暴熔断</h3>
                                    <label className="flex cursor-pointer items-center gap-2 text-xs">
                                        <input
                                            type="checkbox"
                                            checked={disableSelfCheck}
                                            onChange={(e) => setDisableSelfCheck(e.target.checked)}
                                        />
                                        暂停母鸡出口主动 TCP 探测（仅保留跨地区群体掉线熔断）
                                    </label>
                                    <div className="space-y-1.5">
                                        <Label className="text-xs">出口自检目标（逗号分隔 主机:端口）</Label>
                                        <Input
                                            value={selfCheckTargets}
                                            onChange={(e) => setSelfCheckTargets(e.target.value)}
                                            placeholder="1.1.1.1:443, 8.8.8.8:443, 223.5.5.5:443"
                                        />
                                    </div>
                                    <div className="grid grid-cols-3 gap-2">
                                        <div className="space-y-1.5">
                                            <Label className="text-xs">最少同时掉线(台)</Label>
                                            <Input
                                                type="number"
                                                min={2}
                                                max={100}
                                                value={minOfflineCount}
                                                onChange={(e) => setMinOfflineCount(e.target.value)}
                                            />
                                        </div>
                                        <div className="space-y-1.5">
                                            <Label className="text-xs">同时掉线比例(%)</Label>
                                            <Input
                                                type="number"
                                                min={10}
                                                max={100}
                                                value={minOfflinePct}
                                                onChange={(e) => setMinOfflinePct(e.target.value)}
                                            />
                                        </div>
                                        <div className="space-y-1.5">
                                            <Label className="text-xs">恢复宽限期(秒)</Label>
                                            <Input
                                                type="number"
                                                min={10}
                                                max={600}
                                                value={graceSec}
                                                onChange={(e) => setGraceSec(e.target.value)}
                                            />
                                        </div>
                                    </div>
                                    <p className="text-[11px] leading-relaxed text-muted-foreground">
                                        当母鸡自身出口全断，或 45 秒内跨 ≥2 个地区同时失联超过阈值时，自动暂停单机离线告警、聚合发送 1 条母鸡网络波动提示，并冻结 30/90 天在线率扣减；恢复后等待宽限期再复核。
                                    </p>

                                    <div className="space-y-2.5 border-t pt-3">
                                        <h4 className="text-sm font-semibold">
                                            单机失联多节点交叉见证（防单机 Uptime 误报）
                                        </h4>
                                        <label className="flex cursor-pointer items-center gap-2 text-xs">
                                            <input
                                                type="checkbox"
                                                checked={!disableCrossWitness}
                                                onChange={(e) =>
                                                    setDisableCrossWitness(!e.target.checked)
                                                }
                                            />
                                            启用单机失联交叉见证仲裁（由跨地区在线小鸡并发 ICMP 探测目标公网 IP）
                                        </label>
                                        <div className="grid grid-cols-3 gap-2">
                                            <div className="space-y-1">
                                                <Label className="text-xs">并发见证机(台)</Label>
                                                <Input
                                                    type="number"
                                                    min={1}
                                                    max={6}
                                                    value={witnessMaxProbers}
                                                    onChange={(e) =>
                                                        setWitnessMaxProbers(e.target.value)
                                                    }
                                                />
                                            </div>
                                            <div className="space-y-1">
                                                <Label className="text-xs">最少可达判活</Label>
                                                <Input
                                                    type="number"
                                                    min={1}
                                                    max={5}
                                                    value={witnessMinReachable}
                                                    onChange={(e) =>
                                                        setWitnessMinReachable(e.target.value)
                                                    }
                                                />
                                            </div>
                                            <div className="space-y-1">
                                                <Label className="text-xs">探测超时(秒)</Label>
                                                <Input
                                                    type="number"
                                                    min={3}
                                                    max={20}
                                                    value={witnessTimeoutSec}
                                                    onChange={(e) =>
                                                        setWitnessTimeoutSec(e.target.value)
                                                    }
                                                />
                                            </div>
                                        </div>
                                        <div className="space-y-1">
                                            <Label className="text-xs">
                                                固定见证节点 ID（可选，逗号分隔，留空自动跨地区挑选）
                                            </Label>
                                            <Input
                                                value={witnessServerIDsText}
                                                onChange={(e) =>
                                                    setWitnessServerIDsText(e.target.value)
                                                }
                                                placeholder="留空自动选（例如自动选美西/香港/日本在线机）"
                                            />
                                        </div>
                                        <div className="flex items-center gap-2 pt-1">
                                            <Input
                                                className="h-8 max-w-[180px] text-xs"
                                                value={witnessTestServerID}
                                                onChange={(e) =>
                                                    setWitnessTestServerID(e.target.value)
                                                }
                                                placeholder="输入服务器 ID 实测 (如 26)"
                                            />
                                            <Button
                                                variant="outline"
                                                size="sm"
                                                className="h-8"
                                                onClick={handleWitnessTest}
                                                disabled={witnessTesting}
                                            >
                                                {witnessTesting && (
                                                    <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />
                                                )}
                                                现场交叉探测测试
                                            </Button>
                                        </div>
                                        {witnessTestResult && (
                                            <div className="rounded border bg-background p-2 text-[11px]">
                                                <div className="font-medium">
                                                    #{witnessTestResult.server_id}{" "}
                                                    {witnessTestResult.server_name} (
                                                    {witnessTestResult.target_ip})：
                                                    {witnessTestResult.summary}
                                                </div>
                                                {witnessTestResult.details && (
                                                    <div className="mt-1 flex flex-wrap gap-1.5">
                                                        {witnessTestResult.details.map((d) => (
                                                            <span
                                                                key={d.witness_id}
                                                                className={`rounded border px-1.5 py-0.5 ${
                                                                    d.reachable
                                                                        ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                                                                        : "border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300"
                                                                }`}
                                                            >
                                                                #{d.witness_id} {d.witness_name}
                                                                {d.witness_country
                                                                    ? ` [${d.witness_country}]`
                                                                    : ""}
                                                                :{" "}
                                                                {d.reachable
                                                                    ? `${d.delay_ms ?? 0}ms ✓`
                                                                    : d.error || "不可达"}
                                                            </span>
                                                        ))}
                                                    </div>
                                                )}
                                            </div>
                                        )}
                                    </div>
                                </div>
                            </div>

                            <div className="flex flex-wrap items-center justify-end gap-2 border-t pt-3">
                                <Button variant="outline" size="sm" onClick={handleOpenBootstrap}>
                                    生成备胎机配置 YAML
                                </Button>
                                <Button size="sm" onClick={handleSave} disabled={saving}>
                                    {saving && <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />}
                                    保存配置
                                </Button>
                            </div>
                        </div>
                    )}

                    {pushResult && (
                        <div className="rounded-lg border bg-muted/15 p-3 text-xs">
                            <div className="mb-2 flex items-center justify-between">
                                <div className="font-semibold">
                                    多路备用池下发结果：成功 {pushResult.succeeded} / 跳过{" "}
                                    {pushResult.skipped} / 失败 {pushResult.failed}
                                </div>
                                <Button
                                    variant="ghost"
                                    size="sm"
                                    className="h-6 px-2"
                                    onClick={() => setPushResult(null)}
                                >
                                    <X className="h-3.5 w-3.5" />
                                </Button>
                            </div>
                            <div className="max-h-48 space-y-1 overflow-y-auto">
                                {pushResult.items.map((it) => (
                                    <div
                                        key={it.server_id}
                                        className="flex flex-wrap items-center justify-between gap-2 rounded border bg-background px-2 py-1"
                                    >
                                        <span className="font-medium">
                                            #{it.server_id} {it.server_name}
                                        </span>
                                        <span
                                            className={
                                                it.success
                                                    ? "text-emerald-600 dark:text-emerald-400"
                                                    : it.skipped
                                                      ? "text-muted-foreground"
                                                      : "text-destructive"
                                            }
                                        >
                                            {it.message}
                                            {it.endpoints && it.endpoints.length > 0
                                                ? ` (${it.endpoints.join(" → ")})`
                                                : ""}
                                        </span>
                                    </div>
                                ))}
                            </div>
                        </div>
                    )}
                </CardContent>
            </Card>

            {bootstrap && (
                <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
                    <div className="max-h-[90vh] w-full max-w-2xl overflow-y-auto rounded-xl border bg-background p-5 shadow-xl">
                        <div className="mb-3 flex items-center justify-between">
                            <div>
                                <h3 className="text-base font-semibold">
                                    备胎应急母鸡（Standby）部署配置
                                </h3>
                                <p className="text-xs text-muted-foreground">
                                    已自动生成共享同步密钥；Passkey RP ID 为{" "}
                                    <code className="rounded bg-muted px-1">{bootstrap.passkey_rp_id}</code>
                                    ，可直接复用现有 Passkey 登录 {bootstrap.standby_public_url}。
                                </p>
                            </div>
                            <Button
                                variant="ghost"
                                size="sm"
                                onClick={() => setBootstrap(null)}
                            >
                                <X className="h-4 w-4" />
                            </Button>
                        </div>

                        <div className="space-y-3 text-xs">
                            <div>
                                <div className="mb-1 flex items-center justify-between font-medium">
                                    <span>data/config.yaml</span>
                                    <Button
                                        variant="outline"
                                        size="sm"
                                        className="h-7 px-2 text-xs"
                                        onClick={() => {
                                            copy(bootstrap.config_yaml)
                                            toast.success("已复制 config.yaml")
                                        }}
                                    >
                                        <Copy className="mr-1 h-3 w-3" />
                                        复制
                                    </Button>
                                </div>
                                <pre className="overflow-x-auto rounded-lg border bg-muted/40 p-3 font-mono text-[11px]">
                                    {bootstrap.config_yaml}
                                </pre>
                            </div>

                            <div>
                                <div className="mb-1 flex items-center justify-between font-medium">
                                    <span>docker-compose.yaml</span>
                                    <Button
                                        variant="outline"
                                        size="sm"
                                        className="h-7 px-2 text-xs"
                                        onClick={() => {
                                            copy(bootstrap.docker_compose_yaml)
                                            toast.success("已复制 docker-compose.yaml")
                                        }}
                                    >
                                        <Copy className="mr-1 h-3 w-3" />
                                        复制
                                    </Button>
                                </div>
                                <pre className="overflow-x-auto rounded-lg border bg-muted/40 p-3 font-mono text-[11px]">
                                    {bootstrap.docker_compose_yaml}
                                </pre>
                            </div>
                        </div>
                    </div>
                </div>
            )}
        </section>
    )
}

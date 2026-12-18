import {
    ExpiryNotifyConfigUpdatePayload,
    ExpiryNotifyConfigView,
    ExpiryTriggerMode,
    SMTP_PRESETS,
    SMTPEncryptionMode,
    getExpiryNotifyConfig,
    sendExpiryNotifyNow,
    testExpiryNotifyEmail,
    testExpiryNotifyTelegram,
    updateExpiryNotifyConfig,
} from "@/api/expiry-notify"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { useNotification } from "@/hooks/useNotfication"
import { useServer } from "@/hooks/useServer"
import { buildServerSeqMap, formatServerIdHint, getServerSeq } from "@/lib/server-seq"
import {
    AlertTriangle,
    BellRing,
    CalendarClock,
    CheckCircle2,
    Clock,
    Eye,
    EyeOff,
    Flame,
    History,
    Loader2,
    Mail,
    RefreshCw,
    Save,
    Search,
    Send,
    Wallet,
    XCircle,
} from "lucide-react"
import React, { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { toast } from "sonner"

import "./expiry-notify.css"

const ALERT_DAY_PRESETS = [
    { label: "7 / 3 / 1 / 0 天（推荐）", value: "7,3,1,0" },
    { label: "15 / 7 / 3 / 1 天", value: "15,7,3,1" },
    { label: "30 / 7 / 1 天", value: "30,7,1" },
    { label: "3 / 1 / 0 天", value: "3,1,0" },
]

const TRIGGER_MODES: { value: ExpiryTriggerMode; title: string; desc: string }[] = [
    {
        value: "node_window",
        title: "节点触发 + 窗口聚合（推荐）",
        desc: "当任意一台服务器命中提醒节点（如 7/3/1/0 天）时，自动把当前所有 ≤ 最大阈值天数的临期服务器合并到同一封邮件 / 同一条 TG 消息发给你；无命中节点那天保持安静。",
    },
    {
        value: "daily_digest",
        title: "每日固定汇总",
        desc: "只要当前仍有任意一台服务器处于临期窗口内，每天在设定时间把它们聚合成 1 封邮件 / 1 条 TG 统一提醒。",
    },
    {
        value: "node_exact",
        title: "仅精准节点聚合",
        desc: "仅汇总当天「恰好」命中提醒天数节点的服务器，同一天命中的多台合并为 1 封发送。",
    },
]

const SMTP_ENCRYPTIONS: { value: SMTPEncryptionMode; label: string; defaultPort: number }[] = [
    { value: "ssl", label: "SSL / TLS（常用 465）", defaultPort: 465 },
    { value: "starttls", label: "STARTTLS（常用 587）", defaultPort: 587 },
    { value: "none", label: "无加密 / 自动协商（25）", defaultPort: 25 },
]

function toFormPayload(view: ExpiryNotifyConfigView): ExpiryNotifyConfigUpdatePayload {
    return {
        enabled: view.enabled,
        trigger_mode: view.trigger_mode || "node_window",
        alert_days: view.alert_days || "7,3,1,0",
        schedule_hour: view.schedule_hour ?? 9,
        schedule_minute: view.schedule_minute ?? 0,
        include_overdue: view.include_overdue ?? true,
        skip_auto_renewal: view.skip_auto_renewal ?? false,
        email_enabled: view.email_enabled,
        smtp_host: view.smtp_host || "",
        smtp_port: view.smtp_port || 465,
        smtp_encryption: view.smtp_encryption || "ssl",
        smtp_username: view.smtp_username || "",
        smtp_password: view.smtp_password_masked || "",
        email_from: view.email_from || "",
        email_from_name: view.email_from_name || "",
        email_to: view.email_to || "",
        email_subject_prefix: view.email_subject_prefix || "",
        telegram_enabled: view.telegram_enabled,
        use_ai_ops_telegram: view.use_ai_ops_telegram ?? true,
        telegram_bot_token: view.telegram_bot_token_masked || "",
        telegram_endpoint: view.telegram_endpoint || "https://api.telegram.org",
        telegram_chat_ids: view.telegram_chat_ids || "",
        notification_group_id: view.notification_group_id || 0,
    }
}

function formatRemainCell(hasBilling: boolean, days: number) {
    if (!hasBilling) {
        return (
            <span className="inline-flex items-center gap-1 rounded-full bg-muted px-2.5 py-0.5 text-xs text-muted-foreground">
                未设置到期日
            </span>
        )
    }
    if (days < 0) {
        return (
            <span className="inline-flex items-center gap-1 rounded-full bg-red-500/15 px-2.5 py-0.5 text-xs font-semibold text-red-700 dark:text-red-300">
                <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                已过期 {-days} 天
            </span>
        )
    }
    if (days === 0) {
        return (
            <span className="inline-flex items-center gap-1 rounded-full bg-red-500/15 px-2.5 py-0.5 text-xs font-semibold text-red-700 dark:text-red-300">
                <Flame className="h-3.5 w-3.5" aria-hidden="true" />
                今天到期
            </span>
        )
    }
    if (days <= 3) {
        return (
            <span className="inline-flex items-center gap-1 rounded-full bg-orange-500/15 px-2.5 py-0.5 text-xs font-semibold text-orange-700 dark:text-orange-300">
                <AlertTriangle className="h-3.5 w-3.5" aria-hidden="true" />
                剩余 {days} 天
            </span>
        )
    }
    if (days <= 7) {
        return (
            <span className="inline-flex items-center gap-1 rounded-full bg-amber-500/15 px-2.5 py-0.5 text-xs font-semibold text-amber-800 dark:text-amber-300">
                <Clock className="h-3.5 w-3.5" aria-hidden="true" />
                剩余 {days} 天
            </span>
        )
    }
    return (
        <span className="inline-flex items-center gap-1 rounded-full bg-emerald-500/15 px-2.5 py-0.5 text-xs font-medium text-emerald-700 dark:text-emerald-300">
            <CheckCircle2 className="h-3.5 w-3.5" aria-hidden="true" />
            剩余 {days} 天
        </span>
    )
}

function formatLocalTime(iso?: string) {
    if (!iso) return "尚未发送"
    const d = new Date(iso)
    if (Number.isNaN(d.getTime())) return iso
    return d.toLocaleString("zh-CN", { hour12: false })
}

export default function ExpiryNotifyPage() {
    const { notifierGroup } = useNotification()
    const { servers: canonicalServers } = useServer()
    const serverSeqMap = useMemo(() => buildServerSeqMap(canonicalServers), [canonicalServers])
    const [view, setView] = useState<ExpiryNotifyConfigView | null>(null)
    const [form, setForm] = useState<ExpiryNotifyConfigUpdatePayload | null>(null)
    const [loading, setLoading] = useState(true)
    const [saving, setSaving] = useState(false)
    const [testingEmail, setTestingEmail] = useState(false)
    const [testingTg, setTestingTg] = useState(false)
    const [sendingNow, setSendingNow] = useState(false)
    const [statusMessage, setStatusMessage] = useState("")

    const [showSmtpPass, setShowSmtpPass] = useState(false)
    const [showTgToken, setShowTgToken] = useState(false)
    const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})

    // Preview table search & filter state
    const [filterTab, setFilterTab] = useState<"all" | "window" | "urgent" | "untracked">("all")
    const [searchQuery, setSearchQuery] = useState("")

    const alertDaysRef = useRef<HTMLInputElement>(null)
    const smtpHostRef = useRef<HTMLInputElement>(null)
    const emailToRef = useRef<HTMLInputElement>(null)
    const tgChatRef = useRef<HTMLInputElement>(null)

    const loadData = useCallback(async (silent = false) => {
        if (!silent) setLoading(true)
        try {
            const data = await getExpiryNotifyConfig()
            setView(data)
            setForm(toFormPayload(data))
        } catch (err: any) {
            toast.error("加载到期提醒配置失败", { description: err?.message })
        } finally {
            setLoading(false)
        }
    }, [])

    useEffect(() => {
        void loadData()
    }, [loadData])

    const patchForm = <K extends keyof ExpiryNotifyConfigUpdatePayload>(
        key: K,
        value: ExpiryNotifyConfigUpdatePayload[K],
    ) => {
        setForm((prev) => (prev ? { ...prev, [key]: value } : prev))
        if (fieldErrors[key]) {
            setFieldErrors((prev) => {
                const next = { ...prev }
                delete next[key]
                return next
            })
        }
    }

    const validateField = (key: string, current: ExpiryNotifyConfigUpdatePayload): string => {
        if (key === "alert_days") {
            const nums = current.alert_days
                .split(/[,，;\s]+/)
                .map((s) => s.trim())
                .filter(Boolean)
                .map((s) => Number(s))
                .filter((n) => Number.isInteger(n) && n >= 0 && n <= 365)
            if (nums.length === 0) {
                return "请至少填写一个 0~365 之间的整数天数（例如 7,3,1,0）"
            }
        }
        if (key === "smtp_host" && current.email_enabled && !current.smtp_host.trim()) {
            return "开启邮箱提醒时必须填写 SMTP 服务器地址"
        }
        if (key === "email_to" && current.email_enabled && !current.email_to.includes("@")) {
            return "请填写至少一个有效的收件人邮箱地址"
        }
        if (
            key === "telegram_chat_ids" &&
            current.telegram_enabled &&
            !current.use_ai_ops_telegram &&
            !current.telegram_chat_ids.trim()
        ) {
            return "使用独立 Bot 时请填写目标 Telegram Chat ID"
        }
        return ""
    }

    const handleBlurValidate = (key: string) => {
        if (!form) return
        const msg = validateField(key, form)
        setFieldErrors((prev) => {
            const next = { ...prev }
            if (msg) next[key] = msg
            else delete next[key]
            return next
        })
    }

    const validateAllBeforeSubmit = (current: ExpiryNotifyConfigUpdatePayload): boolean => {
        const nextErrors: Record<string, string> = {}
        for (const k of ["alert_days", "smtp_host", "email_to", "telegram_chat_ids"]) {
            const msg = validateField(k, current)
            if (msg) nextErrors[k] = msg
        }
        setFieldErrors(nextErrors)
        if (Object.keys(nextErrors).length > 0) {
            if (nextErrors.alert_days) alertDaysRef.current?.focus()
            else if (nextErrors.smtp_host) smtpHostRef.current?.focus()
            else if (nextErrors.email_to) emailToRef.current?.focus()
            else if (nextErrors.telegram_chat_ids) tgChatRef.current?.focus()
            toast.error("请先修正表单中的必填项")
            return false
        }
        return true
    }

    const handleSave = async (e: React.FormEvent<HTMLFormElement>) => {
        e.preventDefault()
        if (!form || saving) return
        if (!validateAllBeforeSubmit(form)) return
        setSaving(true)
        setStatusMessage("")
        try {
            const updated = await updateExpiryNotifyConfig(form)
            setView(updated)
            setForm(toFormPayload(updated))
            setStatusMessage("到期提醒配置已保存生效")
            toast.success("到期提醒配置已保存")
        } catch (err: any) {
            toast.error("保存失败", { description: err?.message })
        } finally {
            setSaving(false)
        }
    }

    const handleTestEmail = async () => {
        if (!form || testingEmail) return
        if (!form.smtp_host.trim() || !form.email_to.includes("@")) {
            const errs: Record<string, string> = {}
            if (!form.smtp_host.trim()) errs.smtp_host = "请先填写 SMTP 服务器地址"
            if (!form.email_to.includes("@")) errs.email_to = "请先填写收件人邮箱"
            setFieldErrors((prev) => ({ ...prev, ...errs }))
            if (errs.smtp_host) smtpHostRef.current?.focus()
            else emailToRef.current?.focus()
            toast.error("请先填好 SMTP 地址和收件人邮箱")
            return
        }
        setTestingEmail(true)
        setStatusMessage("")
        try {
            const res = await testExpiryNotifyEmail(form)
            setStatusMessage(res.message)
            toast.success("测试邮件发送成功", { description: res.message })
            await loadData(true)
        } catch (err: any) {
            toast.error("测试邮件发送失败", { description: err?.message })
            await loadData(true)
        } finally {
            setTestingEmail(false)
        }
    }

    const handleTestTelegram = async () => {
        if (!form || testingTg) return
        setTestingTg(true)
        setStatusMessage("")
        try {
            const res = await testExpiryNotifyTelegram(form)
            setStatusMessage(res.message)
            toast.success("测试 Telegram 发送成功", { description: res.message })
            await loadData(true)
        } catch (err: any) {
            toast.error("测试 Telegram 发送失败", { description: err?.message })
            await loadData(true)
        } finally {
            setTestingTg(false)
        }
    }

    const handleSendNow = async () => {
        if (sendingNow) return
        setSendingNow(true)
        setStatusMessage("")
        try {
            const res = await sendExpiryNotifyNow()
            setStatusMessage(res.message)
            toast.success("聚合提醒已推送", { description: res.message })
            await loadData(true)
        } catch (err: any) {
            toast.error("立即发送失败", { description: err?.message })
            await loadData(true)
        } finally {
            setSendingNow(false)
        }
    }

    const filteredServers = useMemo(() => {
        if (!view?.servers) return []
        const q = searchQuery.trim().toLowerCase()
        return view.servers.filter((s) => {
            if (filterTab === "window" && !s.in_window) return false
            if (filterTab === "urgent" && (!s.has_billing || s.remain_days > 3)) return false
            if (filterTab === "untracked" && s.has_billing) return false
            if (q) {
                const hay = `${s.server_name} ${s.vendor || ""} ${s.expiry_date_str || ""} ${s.amount || ""}`.toLowerCase()
                if (!hay.includes(q)) return false
            }
            return true
        })
    }, [view?.servers, filterTab, searchQuery])

    if (loading || !view || !form) {
        return (
            <div className="flex min-h-[260px] items-center justify-center gap-2 text-sm text-muted-foreground">
                <Loader2 className="h-4 w-4 animate-spin" />
                正在加载服务器到期提醒中心...
            </div>
        )
    }

    return (
        <div className="mx-auto max-w-6xl space-y-6 px-4 py-6 sm:px-6">
            {/* Header Bar */}
            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div>
                    <h1 className="flex items-center gap-2 text-2xl font-bold tracking-tight">
                        <CalendarClock className="h-6 w-6 text-primary" aria-hidden="true" />
                        <span>服务器到期聚合提醒中心</span>
                    </h1>
                    <p className="mt-1 text-sm text-muted-foreground">
                        自动读取各服务器公开备注中的到期日与账单周期，按设定窗口将多台临期服务器
                        <strong>聚合成同一封邮件与同一条 Telegram 消息</strong>推送，拒绝刷屏。
                    </p>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={() => void loadData()}
                        className="gap-1.5"
                    >
                        <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
                        刷新状态
                    </Button>
                    <Button
                        type="button"
                        size="sm"
                        disabled={sendingNow}
                        onClick={() => void handleSendNow()}
                        className="gap-1.5"
                    >
                        {sendingNow ? (
                            <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                        ) : (
                            <Send className="h-3.5 w-3.5" aria-hidden="true" />
                        )}
                        立即发一次聚合提醒
                    </Button>
                </div>
            </div>

            {/* Live accessible status region */}
            <div role="status" aria-live="polite" className="sr-only">
                {statusMessage}
            </div>

            {/* Top KPI Summary Cards */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                <Card>
                    <CardContent className="flex items-center justify-between p-4">
                        <div>
                            <p className="text-xs text-muted-foreground">定时聚合提醒</p>
                            <p className="mt-1 text-lg font-bold">
                                {view.enabled ? "已开启" : "未开启"}
                            </p>
                            <p className="mt-0.5 text-xs text-muted-foreground">
                                每日 {String(view.schedule_hour).padStart(2, "0")}:
                                {String(view.schedule_minute).padStart(2, "0")} ({view.server_timezone})
                            </p>
                        </div>
                        <BellRing
                            className={`h-7 w-7 ${view.enabled ? "text-emerald-600 dark:text-emerald-400" : "text-muted-foreground"}`}
                            aria-hidden="true"
                        />
                    </CardContent>
                </Card>

                <Card>
                    <CardContent className="flex items-center justify-between p-4">
                        <div>
                            <p className="text-xs text-muted-foreground">当前窗口内临期</p>
                            <p className="mt-1 text-lg font-bold">
                                {view.window_count} 台
                                {view.urgent_count > 0 && (
                                    <span className="ml-2 rounded-full bg-red-500/15 px-2 py-0.5 text-xs font-semibold text-red-700 dark:text-red-300">
                                        {view.urgent_count} 台紧急
                                    </span>
                                )}
                            </p>
                            <p className="mt-0.5 text-xs text-muted-foreground">
                                已纳管 {view.tracked_count} 台 · 未填到期 {view.untracked_count} 台
                            </p>
                        </div>
                        <AlertTriangle
                            className={`h-7 w-7 ${view.urgent_count > 0 ? "text-red-500" : "text-amber-500"}`}
                            aria-hidden="true"
                        />
                    </CardContent>
                </Card>

                <Card>
                    <CardContent className="flex items-center justify-between p-4">
                        <div>
                            <p className="text-xs text-muted-foreground">窗口内预计续费</p>
                            <p className="mt-1 text-lg font-bold">
                                {view.window_cost_summary || "¥0.00"}
                            </p>
                            <p className="mt-0.5 text-xs text-muted-foreground">
                                预警节点：{view.alert_days} 天
                            </p>
                        </div>
                        <Wallet className="h-7 w-7 text-primary" aria-hidden="true" />
                    </CardContent>
                </Card>

                <Card>
                    <CardContent className="flex items-center justify-between p-4">
                        <div className="min-w-0">
                            <p className="text-xs text-muted-foreground">最近一次提醒</p>
                            <p className="mt-1 truncate text-sm font-semibold">
                                {view.last_sent_at ? formatLocalTime(view.last_sent_at) : "尚无发送记录"}
                            </p>
                            <p className="mt-0.5 truncate text-xs text-muted-foreground">
                                {view.last_sent_summary || "配置好通道后可点下方按钮测试"}
                            </p>
                        </div>
                        <History className="h-7 w-7 shrink-0 text-muted-foreground" aria-hidden="true" />
                    </CardContent>
                </Card>
            </div>

            {/* Configuration Form */}
            <form
                method="post"
                action="/api/v1/expiry-notify/config"
                aria-labelledby="expiry-config-heading"
                onSubmit={handleSave}
                noValidate
                className="space-y-6"
            >
                <Card>
                    <CardHeader className="pb-3">
                        <div className="flex flex-wrap items-center justify-between gap-3">
                            <div>
                                <CardTitle id="expiry-config-heading" className="text-lg">
                                    1. 提醒规则与聚合策略
                                </CardTitle>
                                <CardDescription>
                                    决定什么时候触发检查，以及如何把临近到期的多台服务器聚合为一条提醒。
                                </CardDescription>
                            </div>
                            <div className="flex items-center gap-2.5">
                                <Switch
                                    id="expiry-master-enabled"
                                    checked={form.enabled}
                                    onCheckedChange={(v) => patchForm("enabled", v)}
                                />
                                <Label
                                    htmlFor="expiry-master-enabled"
                                    className="cursor-pointer text-sm font-semibold"
                                >
                                    {form.enabled ? "已开启每日自动提醒" : "暂未开启自动提醒"}
                                </Label>
                            </div>
                        </div>
                    </CardHeader>
                    <CardContent className="space-y-5">
                        {/* Trigger mode radio fieldset (2-5 exclusive options -> radio group per forms guide) */}
                        <fieldset className="space-y-2.5 rounded-lg border p-4">
                            <legend className="px-1 text-sm font-semibold">聚合触发模式</legend>
                            <div className="grid grid-cols-1 gap-2.5 md:grid-cols-3">
                                {TRIGGER_MODES.map((m) => {
                                    const radioId = `trigger-mode-${m.value}`
                                    const selected = form.trigger_mode === m.value
                                    return (
                                        <div
                                            key={m.value}
                                            className={`flex items-start gap-2.5 rounded-lg border p-3 transition-colors ${
                                                selected
                                                    ? "border-primary bg-primary/5"
                                                    : "border-border hover:bg-muted/40"
                                            }`}
                                        >
                                            <input
                                                id={radioId}
                                                name="trigger_mode"
                                                type="radio"
                                                value={m.value}
                                                checked={selected}
                                                onChange={() => patchForm("trigger_mode", m.value)}
                                                className="mt-1 h-4 w-4 shrink-0 accent-primary"
                                            />
                                            <label htmlFor={radioId} className="cursor-pointer space-y-1">
                                                <span className="block text-sm font-semibold">
                                                    {m.title}
                                                </span>
                                                <span className="block text-xs leading-relaxed text-muted-foreground">
                                                    {m.desc}
                                                </span>
                                            </label>
                                        </div>
                                    )
                                })}
                            </div>
                        </fieldset>

                        <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
                            <div className="space-y-1.5 md:col-span-2">
                                <Label htmlFor="expiry-alert-days" className="text-sm font-medium">
                                    提前提醒天数节点 <span aria-hidden="true">*</span>
                                </Label>
                                <Input
                                    ref={alertDaysRef}
                                    id="expiry-alert-days"
                                    name="alert_days"
                                    type="text"
                                    inputMode="text"
                                    autoCorrect="off"
                                    autoCapitalize="none"
                                    spellCheck={false}
                                    required
                                    aria-invalid={Boolean(fieldErrors.alert_days)}
                                    aria-describedby="expiry-alert-days-help"
                                    value={form.alert_days}
                                    onChange={(e) => patchForm("alert_days", e.target.value)}
                                    onBlur={() => handleBlurValidate("alert_days")}
                                    placeholder="7,3,1,0"
                                />
                                {fieldErrors.alert_days ? (
                                    <p
                                        id="expiry-alert-days-help"
                                        className="text-xs font-medium text-destructive"
                                    >
                                        {fieldErrors.alert_days}
                                    </p>
                                ) : (
                                    <p
                                        id="expiry-alert-days-help"
                                        className="text-xs text-muted-foreground"
                                    >
                                        英文逗号分隔（0 表示今天到期），最大数字同时作为「窗口聚合」的覆盖天数。
                                    </p>
                                )}
                                <div className="flex flex-wrap gap-1.5 pt-1">
                                    {ALERT_DAY_PRESETS.map((p) => (
                                        <Button
                                            key={p.value}
                                            type="button"
                                            variant="outline"
                                            size="sm"
                                            className="h-7 px-2.5 text-xs"
                                            onClick={() => patchForm("alert_days", p.value)}
                                        >
                                            {p.label}
                                        </Button>
                                    ))}
                                </div>
                            </div>

                            <div className="space-y-1.5">
                                <Label htmlFor="expiry-schedule-hour" className="text-sm font-medium">
                                    每日发送时间（{view.server_timezone}）
                                </Label>
                                <div className="flex items-center gap-2">
                                    <select
                                        id="expiry-schedule-hour"
                                        name="schedule_hour"
                                        value={form.schedule_hour}
                                        onChange={(e) =>
                                            patchForm("schedule_hour", Number(e.target.value))
                                        }
                                        className="flex h-10 w-full rounded-md border border-input bg-background px-3 py-2 text-sm"
                                    >
                                        {Array.from({ length: 24 }, (_, h) => (
                                            <option key={h} value={h}>
                                                {String(h).padStart(2, "0")} 时
                                            </option>
                                        ))}
                                    </select>
                                    <span className="text-muted-foreground">:</span>
                                    <select
                                        id="expiry-schedule-minute"
                                        name="schedule_minute"
                                        aria-label="每日发送分钟"
                                        value={form.schedule_minute}
                                        onChange={(e) =>
                                            patchForm("schedule_minute", Number(e.target.value))
                                        }
                                        className="flex h-10 w-full rounded-md border border-input bg-background px-3 py-2 text-sm"
                                    >
                                        {[0, 5, 10, 15, 20, 30, 40, 45, 50, 55].map((m) => (
                                            <option key={m} value={m}>
                                                {String(m).padStart(2, "0")} 分
                                            </option>
                                        ))}
                                    </select>
                                </div>
                                <p className="text-xs text-muted-foreground">
                                    每天仅在该时间触发一次，重启面板也不会重复发。
                                </p>
                            </div>
                        </div>

                        <div className="grid grid-cols-1 gap-3 border-t pt-4 sm:grid-cols-2">
                            <div className="flex items-start gap-2.5">
                                <input
                                    id="expiry-include-overdue"
                                    name="include_overdue"
                                    type="checkbox"
                                    checked={form.include_overdue}
                                    onChange={(e) => patchForm("include_overdue", e.target.checked)}
                                    className="mt-0.5 h-4 w-4 rounded accent-primary"
                                />
                                <label htmlFor="expiry-include-overdue" className="cursor-pointer text-sm">
                                    <span className="font-medium">包含已过期服务器</span>
                                    <span className="block text-xs text-muted-foreground">
                                        未勾自动续费且已过期的机器也纳入汇总提醒
                                    </span>
                                </label>
                            </div>
                            <div className="flex items-start gap-2.5">
                                <input
                                    id="expiry-skip-auto"
                                    name="skip_auto_renewal"
                                    type="checkbox"
                                    checked={form.skip_auto_renewal}
                                    onChange={(e) => patchForm("skip_auto_renewal", e.target.checked)}
                                    className="mt-0.5 h-4 w-4 rounded accent-primary"
                                />
                                <label htmlFor="expiry-skip-auto" className="cursor-pointer text-sm">
                                    <span className="font-medium">跳过标记了「自动续费」的服务器</span>
                                    <span className="block text-xs text-muted-foreground">
                                        默认关闭：因为探针里勾自动续费通常只为自动滚下个周期，实际仍需提醒
                                    </span>
                                </label>
                            </div>
                        </div>
                    </CardContent>
                </Card>

                {/* Channels Grid: SMTP Email + Telegram */}
                <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
                    {/* SMTP Email Channel */}
                    <Card>
                        <CardHeader className="pb-3">
                            <div className="flex items-center justify-between gap-2">
                                <div>
                                    <CardTitle className="flex items-center gap-2 text-lg">
                                        <Mail className="h-5 w-5 text-primary" aria-hidden="true" />
                                        <span>2. 邮箱提醒（SMTP 聚合邮件）</span>
                                    </CardTitle>
                                    <CardDescription>
                                        多台临期服务器自动汇总到同一封 HTML 表格邮件中发送。
                                    </CardDescription>
                                </div>
                                <div className="flex items-center gap-2">
                                    <Switch
                                        id="expiry-email-enabled"
                                        checked={form.email_enabled}
                                        onCheckedChange={(v) => patchForm("email_enabled", v)}
                                    />
                                    <Label htmlFor="expiry-email-enabled" className="cursor-pointer text-xs font-semibold">
                                        {form.email_enabled ? "已启用" : "关闭"}
                                    </Label>
                                </div>
                            </div>
                        </CardHeader>
                        <CardContent className="space-y-4">
                            <div className="flex flex-wrap items-center gap-1.5">
                                <span className="text-xs text-muted-foreground">快捷填充：</span>
                                {SMTP_PRESETS.map((preset) => (
                                    <Button
                                        key={preset.id}
                                        type="button"
                                        variant="outline"
                                        size="sm"
                                        className="h-7 px-2.5 text-xs"
                                        onClick={() => {
                                            patchForm("smtp_host", preset.host)
                                            patchForm("smtp_port", preset.port)
                                            patchForm("smtp_encryption", preset.encryption)
                                            toast.info(`已填充 ${preset.label} 参数`, {
                                                description: preset.hint,
                                            })
                                        }}
                                    >
                                        {preset.label}
                                    </Button>
                                ))}
                            </div>

                            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                                <div className="space-y-1.5 sm:col-span-2">
                                    <Label htmlFor="smtp-host">SMTP 服务器</Label>
                                    <Input
                                        ref={smtpHostRef}
                                        id="smtp-host"
                                        name="smtp_host"
                                        type="text"
                                        autoCorrect="off"
                                        autoCapitalize="none"
                                        spellCheck={false}
                                        aria-invalid={Boolean(fieldErrors.smtp_host)}
                                        aria-describedby="smtp-host-err"
                                        value={form.smtp_host}
                                        onChange={(e) => patchForm("smtp_host", e.target.value)}
                                        onBlur={() => handleBlurValidate("smtp_host")}
                                        placeholder="如 mail.yp.fyi / smtp.qq.com"
                                    />
                                    {fieldErrors.smtp_host && (
                                        <p id="smtp-host-err" className="text-xs text-destructive">
                                            {fieldErrors.smtp_host}
                                        </p>
                                    )}
                                </div>
                                <div className="space-y-1.5">
                                    <Label htmlFor="smtp-port">端口</Label>
                                    <Input
                                        id="smtp-port"
                                        name="smtp_port"
                                        type="text"
                                        inputMode="numeric"
                                        pattern="\d{1,5}"
                                        value={String(form.smtp_port)}
                                        onChange={(e) => {
                                            const v = Number(e.target.value.replace(/\D/g, ""))
                                            patchForm("smtp_port", v || 0)
                                        }}
                                        placeholder="465"
                                    />
                                </div>
                            </div>

                            <fieldset className="space-y-2 rounded-lg border p-3">
                                <legend className="px-1 text-xs font-semibold">加密方式</legend>
                                <div className="flex flex-wrap gap-3">
                                    {SMTP_ENCRYPTIONS.map((enc) => {
                                        const id = `smtp-enc-${enc.value}`
                                        return (
                                            <div key={enc.value} className="flex items-center gap-1.5">
                                                <input
                                                    id={id}
                                                    name="smtp_encryption"
                                                    type="radio"
                                                    value={enc.value}
                                                    checked={form.smtp_encryption === enc.value}
                                                    onChange={() => {
                                                        patchForm("smtp_encryption", enc.value)
                                                        if (
                                                            form.smtp_port === 465 ||
                                                            form.smtp_port === 587 ||
                                                            form.smtp_port === 25 ||
                                                            !form.smtp_port
                                                        ) {
                                                            patchForm("smtp_port", enc.defaultPort)
                                                        }
                                                    }}
                                                    className="h-4 w-4 accent-primary"
                                                />
                                                <label htmlFor={id} className="cursor-pointer text-xs">
                                                    {enc.label}
                                                </label>
                                            </div>
                                        )
                                    })}
                                </div>
                            </fieldset>

                            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                <div className="space-y-1.5">
                                    <Label htmlFor="smtp-username">SMTP 用户名 / 邮箱</Label>
                                    <Input
                                        id="smtp-username"
                                        name="smtp_username"
                                        type="text"
                                        autoComplete="username"
                                        autoCorrect="off"
                                        autoCapitalize="none"
                                        spellCheck={false}
                                        value={form.smtp_username}
                                        onChange={(e) => patchForm("smtp_username", e.target.value)}
                                        placeholder="如 notice@yp.fyi"
                                    />
                                </div>
                                <div className="space-y-1.5">
                                    <Label htmlFor="smtp-password">SMTP 密码 / 授权码</Label>
                                    <div className="flex items-center gap-1.5">
                                        <Input
                                            id="smtp-password"
                                            name="smtp_password"
                                            type={showSmtpPass ? "text" : "password"}
                                            autoComplete="new-password"
                                            value={form.smtp_password}
                                            onChange={(e) =>
                                                patchForm("smtp_password", e.target.value)
                                            }
                                            placeholder={
                                                view.has_smtp_password
                                                    ? "已保存（留原掩码不变）"
                                                    : "填写邮箱密码或授权码"
                                            }
                                        />
                                        <Button
                                            type="button"
                                            variant="outline"
                                            size="icon"
                                            aria-pressed={showSmtpPass}
                                            aria-label={showSmtpPass ? "隐藏密码" : "显示密码"}
                                            onClick={() => setShowSmtpPass((v) => !v)}
                                        >
                                            {showSmtpPass ? (
                                                <EyeOff className="h-4 w-4" aria-hidden="true" />
                                            ) : (
                                                <Eye className="h-4 w-4" aria-hidden="true" />
                                            )}
                                        </Button>
                                    </div>
                                </div>
                            </div>

                            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                <div className="space-y-1.5">
                                    <Label htmlFor="email-from">发件人邮箱（选填）</Label>
                                    <Input
                                        id="email-from"
                                        name="email_from"
                                        type="email"
                                        autoCorrect="off"
                                        autoCapitalize="none"
                                        spellCheck={false}
                                        value={form.email_from}
                                        onChange={(e) => patchForm("email_from", e.target.value)}
                                        placeholder="留空默认与 SMTP 用户名一致"
                                    />
                                </div>
                                <div className="space-y-1.5">
                                    <Label htmlFor="email-from-name">发件人昵称（选填）</Label>
                                    <Input
                                        id="email-from-name"
                                        name="email_from_name"
                                        type="text"
                                        value={form.email_from_name}
                                        onChange={(e) => patchForm("email_from_name", e.target.value)}
                                        placeholder={view.site_name}
                                    />
                                </div>
                            </div>

                            <div className="space-y-1.5">
                                <Label htmlFor="email-to">
                                    收件人邮箱 <span aria-hidden="true">*</span>
                                </Label>
                                <Input
                                    ref={emailToRef}
                                    id="email-to"
                                    name="email_to"
                                    type="text"
                                    autoCorrect="off"
                                    autoCapitalize="none"
                                    spellCheck={false}
                                    aria-invalid={Boolean(fieldErrors.email_to)}
                                    aria-describedby="email-to-help"
                                    value={form.email_to}
                                    onChange={(e) => patchForm("email_to", e.target.value)}
                                    onBlur={() => handleBlurValidate("email_to")}
                                    placeholder="多个收件人用英文逗号隔开，如 you@yp.fyi, backup@gmail.com"
                                />
                                {fieldErrors.email_to ? (
                                    <p id="email-to-help" className="text-xs text-destructive">
                                        {fieldErrors.email_to}
                                    </p>
                                ) : (
                                    <p id="email-to-help" className="text-xs text-muted-foreground">
                                        支持填写多个邮箱，同一次提醒只发一封汇总表格邮件。
                                    </p>
                                )}
                            </div>

                            <div className="space-y-1.5">
                                <Label htmlFor="email-prefix">邮件标题前缀（选填）</Label>
                                <Input
                                    id="email-prefix"
                                    name="email_subject_prefix"
                                    type="text"
                                    value={form.email_subject_prefix}
                                    onChange={(e) =>
                                        patchForm("email_subject_prefix", e.target.value)
                                    }
                                    placeholder={`默认 [${view.site_name}]`}
                                />
                            </div>

                            <div className="flex justify-end pt-1">
                                <Button
                                    type="button"
                                    variant="outline"
                                    size="sm"
                                    disabled={testingEmail}
                                    onClick={() => void handleTestEmail()}
                                    className="gap-1.5"
                                >
                                    {testingEmail ? (
                                        <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                                    ) : (
                                        <Mail className="h-3.5 w-3.5" aria-hidden="true" />
                                    )}
                                    发送测试聚合邮件
                                </Button>
                            </div>
                        </CardContent>
                    </Card>

                    {/* Telegram Channel + Optional Webhook */}
                    <div className="space-y-6">
                        <Card>
                            <CardHeader className="pb-3">
                                <div className="flex items-center justify-between gap-2">
                                    <div>
                                        <CardTitle className="flex items-center gap-2 text-lg">
                                            <Send className="h-5 w-5 text-primary" aria-hidden="true" />
                                            <span>3. Telegram 提醒（聚合卡片）</span>
                                        </CardTitle>
                                        <CardDescription>
                                            把临期服务器合并成一条精简的 Telegram 消息推送给你。
                                        </CardDescription>
                                    </div>
                                    <div className="flex items-center gap-2">
                                        <Switch
                                            id="expiry-tg-enabled"
                                            checked={form.telegram_enabled}
                                            onCheckedChange={(v) => patchForm("telegram_enabled", v)}
                                        />
                                        <Label htmlFor="expiry-tg-enabled" className="cursor-pointer text-xs font-semibold">
                                            {form.telegram_enabled ? "已启用" : "关闭"}
                                        </Label>
                                    </div>
                                </div>
                            </CardHeader>
                            <CardContent className="space-y-4">
                                <div className="rounded-lg border bg-muted/35 p-3">
                                    <div className="flex items-start gap-2.5">
                                        <input
                                            id="expiry-use-aiops-tg"
                                            name="use_ai_ops_telegram"
                                            type="checkbox"
                                            checked={form.use_ai_ops_telegram}
                                            onChange={(e) =>
                                                patchForm("use_ai_ops_telegram", e.target.checked)
                                            }
                                            className="mt-0.5 h-4 w-4 rounded accent-primary"
                                        />
                                        <label
                                            htmlFor="expiry-use-aiops-tg"
                                            className="cursor-pointer space-y-1 text-sm"
                                        >
                                            <span className="font-semibold">
                                                直接复用 AI 运维助手的 Telegram 机器人（免重复填）
                                            </span>
                                            <span
                                                className={`block text-xs ${
                                                    view.ai_ops_telegram_ready
                                                        ? "text-emerald-700 dark:text-emerald-300"
                                                        : "text-amber-700 dark:text-amber-300"
                                                }`}
                                            >
                                                {view.effective_telegram_hint}
                                            </span>
                                        </label>
                                    </div>
                                </div>

                                {!form.use_ai_ops_telegram && (
                                    <div className="space-y-3">
                                        <div className="space-y-1.5">
                                            <Label htmlFor="tg-token">独立 Bot Token</Label>
                                            <div className="flex items-center gap-1.5">
                                                <Input
                                                    id="tg-token"
                                                    name="telegram_bot_token"
                                                    type={showTgToken ? "text" : "password"}
                                                    autoComplete="new-password"
                                                    value={form.telegram_bot_token}
                                                    onChange={(e) =>
                                                        patchForm("telegram_bot_token", e.target.value)
                                                    }
                                                    placeholder="123456:ABC-DEF..."
                                                />
                                                <Button
                                                    type="button"
                                                    variant="outline"
                                                    size="icon"
                                                    aria-pressed={showTgToken}
                                                    aria-label={showTgToken ? "隐藏 Token" : "显示 Token"}
                                                    onClick={() => setShowTgToken((v) => !v)}
                                                >
                                                    {showTgToken ? (
                                                        <EyeOff className="h-4 w-4" aria-hidden="true" />
                                                    ) : (
                                                        <Eye className="h-4 w-4" aria-hidden="true" />
                                                    )}
                                                </Button>
                                            </div>
                                        </div>

                                        <div className="space-y-1.5">
                                            <Label htmlFor="tg-chat-ids">
                                                目标 Chat ID（多个用逗号分隔）
                                            </Label>
                                            <Input
                                                ref={tgChatRef}
                                                id="tg-chat-ids"
                                                name="telegram_chat_ids"
                                                type="text"
                                                autoCorrect="off"
                                                autoCapitalize="none"
                                                spellCheck={false}
                                                aria-invalid={Boolean(fieldErrors.telegram_chat_ids)}
                                                value={form.telegram_chat_ids}
                                                onChange={(e) =>
                                                    patchForm("telegram_chat_ids", e.target.value)
                                                }
                                                onBlur={() => handleBlurValidate("telegram_chat_ids")}
                                                placeholder="如 5279033136"
                                            />
                                            {fieldErrors.telegram_chat_ids && (
                                                <p className="text-xs text-destructive">
                                                    {fieldErrors.telegram_chat_ids}
                                                </p>
                                            )}
                                        </div>

                                        <div className="space-y-1.5">
                                            <Label htmlFor="tg-endpoint">
                                                Telegram API 地址（选填反代）
                                            </Label>
                                            <Input
                                                id="tg-endpoint"
                                                name="telegram_endpoint"
                                                type="url"
                                                autoCorrect="off"
                                                autoCapitalize="none"
                                                spellCheck={false}
                                                value={form.telegram_endpoint}
                                                onChange={(e) =>
                                                    patchForm("telegram_endpoint", e.target.value)
                                                }
                                                placeholder="https://api.telegram.org"
                                            />
                                        </div>
                                    </div>
                                )}

                                <div className="flex justify-end pt-1">
                                    <Button
                                        type="button"
                                        variant="outline"
                                        size="sm"
                                        disabled={testingTg}
                                        onClick={() => void handleTestTelegram()}
                                        className="gap-1.5"
                                    >
                                        {testingTg ? (
                                            <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                                        ) : (
                                            <Send className="h-3.5 w-3.5" aria-hidden="true" />
                                        )}
                                        发送测试 TG 提醒
                                    </Button>
                                </div>
                            </CardContent>
                        </Card>

                        {/* Optional Nezha Webhook Notification Group */}
                        <Card>
                            <CardHeader className="pb-3">
                                <CardTitle className="text-base">
                                    附带转发到哪吒通知组（可选）
                                </CardTitle>
                                <CardDescription>
                                    如果还想同步推送到 Bark / 飞书 / 钉钉等已有 Webhook 通知组，可在这里顺便选一个。
                                </CardDescription>
                            </CardHeader>
                            <CardContent>
                                <Label htmlFor="expiry-webhook-group" className="mb-1.5 block text-xs">
                                    哪吒通知组
                                </Label>
                                <select
                                    id="expiry-webhook-group"
                                    name="notification_group_id"
                                    value={form.notification_group_id}
                                    onChange={(e) =>
                                        patchForm("notification_group_id", Number(e.target.value))
                                    }
                                    className="flex h-10 w-full rounded-md border border-input bg-background px-3 py-2 text-sm"
                                >
                                    <option value={0}>不额外转发（仅使用上方邮箱 / TG）</option>
                                    {(notifierGroup || []).map((g) => (
                                        <option key={g.group.id} value={g.group.id}>
                                            #{g.group.id} · {g.group.name}
                                        </option>
                                    ))}
                                </select>
                            </CardContent>
                        </Card>
                    </div>
                </div>

                {/* Sticky-friendly Submit Bar */}
                <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border bg-card px-4 py-3 shadow-2xs">
                    <p className="text-xs text-muted-foreground">
                        修改任意规则或 SMTP / TG 参数后请点右侧按钮保存；测试按钮会直接使用当前输入框里的参数进行试发。
                    </p>
                    <Button type="submit" disabled={saving} className="min-h-[40px] gap-2 px-6">
                        {saving ? (
                            <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
                        ) : (
                            <Save className="h-4 w-4" aria-hidden="true" />
                        )}
                        保存到期提醒配置
                    </Button>
                </div>
            </form>

            {/* Live Server Expiration Overview Table (follows responsive-table guide) */}
            <Card>
                <CardHeader className="pb-3">
                    <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                        <div>
                            <CardTitle className="text-lg">全部服务器到期状态实时预览</CardTitle>
                            <CardDescription>
                                已按 {view.server_timezone} 时区精准换算到期日，并自动推算开启「自动续费」机器的下一周期。
                            </CardDescription>
                        </div>
                        <search className="flex flex-wrap items-center gap-2">
                            <div className="relative">
                                <Search
                                    className="pointer-events-none absolute left-2.5 top-2.5 h-4 w-4 text-muted-foreground"
                                    aria-hidden="true"
                                />
                                <Input
                                    type="search"
                                    name="server_filter"
                                    aria-label="搜索服务器或商家"
                                    value={searchQuery}
                                    onChange={(e) => setSearchQuery(e.target.value)}
                                    placeholder="搜索机器名 / 商家..."
                                    className="h-9 w-48 pl-8 text-xs sm:w-56"
                                />
                            </div>
                            <div className="flex flex-wrap gap-1">
                                {(
                                    [
                                        { id: "all", label: `全部 (${view.servers.length})` },
                                        { id: "window", label: `临期窗口 (${view.window_count})` },
                                        { id: "urgent", label: `紧急 ≤3天 (${view.urgent_count})` },
                                        { id: "untracked", label: `未填 (${view.untracked_count})` },
                                    ] as const
                                ).map((tab) => (
                                    <Button
                                        key={tab.id}
                                        type="button"
                                        size="sm"
                                        variant={filterTab === tab.id ? "default" : "outline"}
                                        className="h-8 px-2.5 text-xs"
                                        onClick={() => setFilterTab(tab.id)}
                                    >
                                        {tab.label}
                                    </Button>
                                ))}
                            </div>
                        </search>
                    </div>
                </CardHeader>
                <CardContent>
                    <div
                        tabIndex={0}
                        role="region"
                        aria-labelledby="expiry-table-caption"
                        className="expiry-table-wrapper"
                    >
                        <table className="expiry-table">
                            <caption id="expiry-table-caption">
                                共展示 {filteredServers.length} 台服务器（按剩余天数从近到远排序；高亮「本次聚合」的机器会在触发时打包进同一封邮件/TG）
                            </caption>
                            <thead>
                                <tr>
                                    <th scope="col">服务器名称</th>
                                    <th scope="col">商家</th>
                                    <th scope="col">到期日期</th>
                                    <th scope="col">剩余天数</th>
                                    <th scope="col">续费费用</th>
                                    <th scope="col">聚合提醒状态</th>
                                </tr>
                            </thead>
                            <tbody>
                                {filteredServers.length === 0 ? (
                                    <tr>
                                        <td colSpan={6} className="py-8 text-center text-muted-foreground">
                                            当前筛选条件下没有匹配的服务器
                                        </td>
                                    </tr>
                                ) : (
                                    filteredServers.map((s) => (
                                        <tr key={s.server_id}>
                                            <th scope="row">
                                                <div className="flex items-center gap-2">
                                                    <span>{s.server_name}</span>
                                                    <span
                                                        className="font-mono text-xs font-normal tabular-nums text-muted-foreground"
                                                        title={formatServerIdHint(s.server_id)}
                                                    >
                                                        #{getServerSeq(serverSeqMap, s.server_id)}
                                                    </span>
                                                </div>
                                            </th>
                                            <td>{s.vendor || "-"}</td>
                                            <td className="font-mono text-xs">
                                                {s.expiry_date_str || "-"}
                                            </td>
                                            <td>{formatRemainCell(s.has_billing, s.remain_days)}</td>
                                            <td className="whitespace-nowrap text-xs">
                                                {s.amount ? (
                                                    <>
                                                        <span className="font-semibold">{s.amount}</span>
                                                        {s.cycle && (
                                                            <span className="text-muted-foreground">
                                                                {" "}
                                                                / {s.cycle}
                                                            </span>
                                                        )}
                                                    </>
                                                ) : (
                                                    "-"
                                                )}
                                            </td>
                                            <td>
                                                <div className="flex flex-wrap items-center gap-1">
                                                    {s.trigger_hit && (
                                                        <span className="rounded bg-blue-500/15 px-2 py-0.5 text-[11px] font-semibold text-blue-700 dark:text-blue-300">
                                                            命中节点
                                                        </span>
                                                    )}
                                                    {s.in_window && (
                                                        <span className="rounded bg-amber-500/15 px-2 py-0.5 text-[11px] font-semibold text-amber-800 dark:text-amber-300">
                                                            纳入聚合
                                                        </span>
                                                    )}
                                                    {s.auto_renewal && (
                                                        <span className="rounded bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                                                            循环周期
                                                        </span>
                                                    )}
                                                    {s.skipped_reason && (
                                                        <span className="rounded bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                                                            {s.skipped_reason}
                                                        </span>
                                                    )}
                                                    {!s.in_window && !s.skipped_reason && s.has_billing && (
                                                        <span className="text-xs text-muted-foreground">
                                                            正常监控中
                                                        </span>
                                                    )}
                                                </div>
                                            </td>
                                        </tr>
                                    ))
                                )}
                            </tbody>
                        </table>
                    </div>
                </CardContent>
            </Card>

            {/* Recent Send History */}
            <Card>
                <CardHeader className="pb-3">
                    <CardTitle className="flex items-center gap-2 text-base">
                        <History className="h-4 w-4 text-primary" aria-hidden="true" />
                        <span>最近提醒发送记录</span>
                    </CardTitle>
                </CardHeader>
                <CardContent>
                    {view.logs.length === 0 ? (
                        <p className="py-4 text-center text-xs text-muted-foreground">
                            暂无发送记录。配置好 SMTP 邮箱或开启 Telegram 复用后，点击「发送测试聚合邮件」或「发送测试 TG 提醒」即可在这里看到推送记录。
                        </p>
                    ) : (
                        <ul className="divide-y">
                            {view.logs.map((logItem) => (
                                <li
                                    key={logItem.id}
                                    className="flex flex-col gap-1 py-2.5 text-xs sm:flex-row sm:items-center sm:justify-between"
                                >
                                    <div className="flex flex-wrap items-center gap-2">
                                        <span
                                            className={`rounded-full px-2 py-0.5 font-semibold ${
                                                logItem.status === "ok"
                                                    ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
                                                    : logItem.status === "partial"
                                                      ? "bg-amber-500/15 text-amber-800 dark:text-amber-300"
                                                      : "bg-red-500/15 text-red-700 dark:text-red-300"
                                            }`}
                                        >
                                            {logItem.status === "ok"
                                                ? "成功"
                                                : logItem.status === "partial"
                                                  ? "部分成功"
                                                  : "失败"}
                                        </span>
                                        <span className="font-mono text-muted-foreground">
                                            {formatLocalTime(logItem.created_at)}
                                        </span>
                                        <span className="rounded bg-muted px-1.5 py-0.5 text-[11px]">
                                            {logItem.trigger_source} · {logItem.channels || "-"}
                                        </span>
                                        <span className="font-medium text-foreground">
                                            {logItem.summary}
                                        </span>
                                    </div>
                                    {logItem.status === "error" && logItem.detail && (
                                        <p className="max-w-md truncate text-destructive" title={logItem.detail}>
                                            {logItem.detail}
                                        </p>
                                    )}
                                </li>
                            ))}
                        </ul>
                    )}
                </CardContent>
            </Card>
        </div>
    )
}

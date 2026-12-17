import {
    LLM_PROVIDER_PRESETS,
    extractIncidentRollbackBrief,
    hasQuarantinedSSHKeysAction,
    parseToolSteps,
    postAIOpsChat,
} from "@/api/ai-ops"
import AIOpsPage, { SimpleMarkdown } from "@/routes/ai-ops"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { MemoryRouter, Route, Routes } from "react-router-dom"
import { afterEach, describe, expect, it, vi } from "vitest"

const authState = vi.hoisted(() => ({
    loading: false,
    profile: { id: 1, username: "admin", role: 0 } as
        | { id: number; username: string; role: number }
        | undefined,
}))

vi.mock("@/hooks/useAuth", () => ({
    useAuth: () => authState,
}))

vi.mock("@/hooks/useNotfication", () => ({
    useNotification: () => ({ notifierGroup: [] }),
}))

const swrMockState = vi.hoisted(() => ({
    sessions: [] as any[],
    sessionDetail: null as any,
}))

vi.mock("swr", () => ({
    default: (key: string | null) => {
        if (key === "/api/v1/ai-ops/config") {
            return {
                data: {
                    enabled: true,
                    small_base_url: "https://api.deepseek.com/v1",
                    small_api_key_masked: "sk-1••••••••9999",
                    has_small_key: true,
                    small_model: "deepseek-chat",
                    small_reasoning_effort: "low",
                    share_provider: true,
                    large_base_url: "",
                    large_api_key_masked: "",
                    has_large_key: false,
                    large_model: "deepseek-reasoner",
                    large_reasoning_effort: "low",
                    patrol_interval_min: 3,
                    cpu_threshold: 88,
                    mem_threshold: 90,
                    disk_threshold: 88,
                    cooldown_min: 60,
                    offline_threshold_min: 5,
                    offline_ignore_server_ids: "37",
                    online_recovery_notify: true,
                    auto_self_heal: false,
                    notification_group_id: 0,
                    telegram_enabled: false,
                    telegram_bot_token_masked: "",
                    has_telegram_token: false,
                    telegram_endpoint: "https://api.telegram.org",
                    telegram_allowed_chat_ids: "",
                    security_enabled: true,
                    security_auto_respond: true,
                    security_interval_min: 2,
                    trusted_ssh_ips: "23.147.56.205",
                    outbound_spike_mbps: 50,
                    conn_spike_threshold: 1200,
                    servers: [
                        { id: 12, name: "HiNet-Nano" },
                        { id: 37, name: "枣庄初级计划" },
                    ],
                },
                mutate: vi.fn(),
            }
        }
        if (key === "/api/v1/ai-ops/sessions") {
            return { data: swrMockState.sessions, mutate: vi.fn() }
        }
        if (key && key.startsWith("/api/v1/ai-ops/sessions/")) {
            return { data: swrMockState.sessionDetail, mutate: vi.fn() }
        }
        return { data: [], mutate: vi.fn() }
    },
}))

vi.mock("@/api/ai-ops", async (importOriginal) => {
    const actual = await importOriginal<typeof import("@/api/ai-ops")>()
    return {
        ...actual,
        postAIOpsChat: vi.fn().mockResolvedValue({ session_id: 7, message_id: 12 }),
    }
})

afterEach(() => {
    cleanup()
    swrMockState.sessions = []
    swrMockState.sessionDetail = null
    vi.clearAllMocks()
})

describe("AIOpsPage & helpers", () => {
    it("redirects non-admin members away from /dashboard/ai-ops", () => {
        authState.profile = { id: 2, username: "member", role: 1 }
        render(
            <MemoryRouter initialEntries={["/dashboard/ai-ops"]}>
                <Routes>
                    <Route path="/dashboard/ai-ops" element={<AIOpsPage />} />
                    <Route path="/dashboard" element={<div>dashboard home</div>} />
                </Routes>
            </MemoryRouter>,
        )
        expect(screen.getByText("dashboard home")).toBeTruthy()
    })

    it("guards Enter submission during IME composition (isComposing / keyCode 229) and submits on plain Enter", async () => {
        authState.profile = { id: 1, username: "admin", role: 0 }
        // Polyfill scrollIntoView in jsdom
        window.HTMLElement.prototype.scrollIntoView = vi.fn()

        render(
            <MemoryRouter initialEntries={["/dashboard/ai-ops"]}>
                <AIOpsPage />
            </MemoryRouter>,
        )

        const textarea = screen.getByLabelText("输入运维指令") as HTMLTextAreaElement
        fireEvent.change(textarea, { target: { value: "帮我升级香港小鸡的 caddy 容器" } })

        // Simulate IME confirmation Enter (keyCode 229): must NOT submit
        fireEvent.keyDown(textarea, { key: "Enter", keyCode: 229 })
        expect(postAIOpsChat).not.toHaveBeenCalled()

        // Simulate plain Enter: MUST submit
        fireEvent.keyDown(textarea, { key: "Enter", keyCode: 13 })
        await waitFor(() => {
            expect(postAIOpsChat).toHaveBeenCalledWith({
                session_id: 0,
                prompt: "帮我升级香港小鸡的 caddy 容器",
            })
        })
    })

    it("parses tool steps safely and provides Dual-Model presets", () => {
        expect(LLM_PROVIDER_PRESETS.length).toBeGreaterThanOrEqual(5)
        expect(parseToolSteps('[{"tool":"exec_on_server","duration_ms":42}]')).toHaveLength(1)
        expect(parseToolSteps("not-json")).toEqual([])
    })

    it("renders GFM Markdown pipe tables with accessible region & sticky column headers", () => {
        const md = [
            "### 镜像更新清单",
            "| 容器名 | 当前版本 | 最新版本 |",
            "| --- | --- | --- |",
            "| `1Panel-halo` | 2.27.0 | **2.27.3** |",
            "| `1Panel-redis` | 8.10.2 | **8.10.3** |",
        ].join("\n")

        render(<SimpleMarkdown content={md} />)
        const region = screen.getByRole("region", { name: "运维结果数据表" })
        expect(region.getAttribute("tabindex")).toBe("0")
        expect(screen.getByText("1Panel-halo")).toBeTruthy()
        expect(screen.getByText("2.27.3")).toBeTruthy()
        expect(region.querySelectorAll("th[scope='col']")).toHaveLength(3)
    })

    it("renders 1-click resume button on interrupted/error assistant message and continues session", async () => {
        authState.profile = { id: 1, username: "admin", role: 0 }
        window.HTMLElement.prototype.scrollTo = vi.fn()
        swrMockState.sessions = [{ id: 4, title: "帮我升级两个服务器所有容器", source: "web" }]
        swrMockState.sessionDetail = {
            session: { id: 4, title: "帮我升级两个服务器所有容器", source: "web" },
            messages: [
                { id: 11, session_id: 4, role: "user", content: "帮我升级容器", status: "done", tool_steps_json: "" },
                {
                    id: 12,
                    session_id: 4,
                    role: "assistant",
                    content: "❌ 执行出错：context deadline exceeded",
                    model_used: "grok-4.7",
                    status: "error",
                    tool_steps_json: '[{"tool":"exec_on_server","summary":"已完成备份"}]',
                },
            ],
        }

        render(
            <MemoryRouter initialEntries={["/dashboard/ai-ops"]}>
                <AIOpsPage />
            </MemoryRouter>,
        )

        const resumeBtn = await screen.findByRole("button", { name: /接着刚才的进度继续完成/ })
        fireEvent.click(resumeBtn)

        await waitFor(() => {
            expect(postAIOpsChat).toHaveBeenCalledWith(
                expect.objectContaining({
                    session_id: 4,
                }),
            )
        })
    })

    it("sends reasoning_effort override from chat composer when explicitly selected", async () => {
        authState.profile = { id: 1, username: "admin", role: 0 }
        window.HTMLElement.prototype.scrollIntoView = vi.fn()

        render(
            <MemoryRouter initialEntries={["/dashboard/ai-ops"]}>
                <AIOpsPage />
            </MemoryRouter>,
        )

        const effortSelect = screen.getByLabelText("本轮思考强度") as HTMLSelectElement
        fireEvent.change(effortSelect, { target: { value: "minimal" } })

        const textarea = screen.getByLabelText("输入运维指令") as HTMLTextAreaElement
        fireEvent.change(textarea, { target: { value: "快速检查干杯云 SSH 状态" } })
        fireEvent.keyDown(textarea, { key: "Enter", keyCode: 13 })

        await waitFor(() => {
            expect(postAIOpsChat).toHaveBeenCalledWith({
                session_id: 0,
                prompt: "快速检查干杯云 SSH 状态",
                reasoning_effort: "minimal",
            })
        })
    })

    it("detects quarantined SSH key incidents and extracts factual rollback brief without alarmist risk text", () => {
        const inc = {
            id: 301,
            created_at: "2026-12-14T13:44:56Z",
            updated_at: "2026-12-14T13:45:46Z",
            server_id: 2,
            server_name: "AT&T家宽4号线",
            trigger_type: "security_tamper",
            trigger_summary: "🚨 敏感系统文件被篡改变动：/root/.ssh/authorized_keys",
            status: "healed" as const,
            severity: "high" as const,
            small_verdict: "已自动防御止损",
            large_report: [
                "## 【核查结论与风险评估】",
                "结论：非预期变更，已处置。",
                "## 【回滚/恢复命令】",
                "```bash",
                "cp -a /root/ai-sec-quarantine/authorized_keys.20261214_054537 /root/.ssh/authorized_keys",
                "```",
            ].join("\n"),
            tool_steps_json: "[]",
        }
        expect(hasQuarantinedSSHKeysAction(inc)).toBe(true)
        const brief = extractIncidentRollbackBrief(inc)
        expect(brief).toContain("/root/ai-sec-quarantine/authorized_keys.20261214_054537")
        expect(brief).not.toContain("非预期变更，已处置")
    })
})

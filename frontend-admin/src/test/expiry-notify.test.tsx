import ExpiryNotifyPage from "@/routes/expiry-notify"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { MemoryRouter } from "react-router-dom"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

const mocks = vi.hoisted(() => ({
    getExpiryNotifyConfig: vi.fn(),
    updateExpiryNotifyConfig: vi.fn(),
    testExpiryNotifyEmail: vi.fn(),
    testExpiryNotifyTelegram: vi.fn(),
    sendExpiryNotifyNow: vi.fn(),
}))

vi.mock("@/api/expiry-notify", async (importOriginal) => {
    const actual = await importOriginal<typeof import("@/api/expiry-notify")>()
    return {
        ...actual,
        getExpiryNotifyConfig: mocks.getExpiryNotifyConfig,
        updateExpiryNotifyConfig: mocks.updateExpiryNotifyConfig,
        testExpiryNotifyEmail: mocks.testExpiryNotifyEmail,
        testExpiryNotifyTelegram: mocks.testExpiryNotifyTelegram,
        sendExpiryNotifyNow: mocks.sendExpiryNotifyNow,
    }
})

vi.mock("@/hooks/useNotfication", () => ({
    useNotification: () => ({
        notifierGroup: [{ group: { id: 1, name: "默认通知组" }, notifications: [] }],
    }),
}))

const sampleView = {
    enabled: true,
    trigger_mode: "node_window" as const,
    alert_days: "7,3,1,0",
    schedule_hour: 9,
    schedule_minute: 0,
    include_overdue: true,
    skip_auto_renewal: false,
    email_enabled: true,
    smtp_host: "mail.yp.fyi",
    smtp_port: 465,
    smtp_encryption: "ssl" as const,
    smtp_username: "notice@yp.fyi",
    smtp_password_masked: "ab••••••••yz",
    has_smtp_password: true,
    email_from: "notice@yp.fyi",
    email_from_name: "探针管家",
    email_to: "me@yp.fyi",
    email_subject_prefix: "[探针]",
    telegram_enabled: true,
    use_ai_ops_telegram: true,
    telegram_bot_token_masked: "",
    has_telegram_token: false,
    telegram_endpoint: "https://api.telegram.org",
    telegram_chat_ids: "",
    notification_group_id: 0,
    last_scheduled_date: "2026-12-12",
    last_sent_status: "ok",
    last_sent_summary: "已通过 邮箱 + Telegram 聚合提醒 2 台临期服务器",
    last_sent_count: 2,
    ai_ops_telegram_ready: true,
    effective_telegram_hint: "已检测到 AI 运维助手的 Telegram Bot，可直接一键复用",
    server_timezone: "Asia/Shanghai",
    site_name: "MyProbe",
    tracked_count: 26,
    untracked_count: 0,
    window_count: 2,
    urgent_count: 1,
    window_cost_summary: "¥30.94",
    servers: [
        {
            server_id: 12,
            server_name: "HiNet-Nano",
            vendor: "喵云",
            has_billing: true,
            remain_days: 3,
            expiry_date_str: "2026-12-15",
            amount: "¥5.94",
            cycle: "Month",
            auto_renewal: true,
            in_window: true,
            trigger_hit: true,
        },
        {
            server_id: 25,
            server_name: "LAX.AN4.EB.CORONA",
            vendor: "DMIT",
            has_billing: true,
            remain_days: 10,
            expiry_date_str: "2026-12-22",
            amount: "$49.99",
            cycle: "Year",
            auto_renewal: true,
            in_window: false,
            trigger_hit: false,
        },
    ],
    logs: [],
}

beforeEach(() => {
    mocks.getExpiryNotifyConfig.mockResolvedValue(sampleView)
    mocks.updateExpiryNotifyConfig.mockResolvedValue(sampleView)
    mocks.testExpiryNotifyEmail.mockResolvedValue({
        matched: 2,
        message: "测试邮件已发送至 me@yp.fyi（聚合了 2 台临期服务器）",
    })
    mocks.testExpiryNotifyTelegram.mockResolvedValue({
        matched: 2,
        message: "测试 Telegram 提醒已发送（聚合了 2 台临期服务器）",
    })
})

afterEach(() => {
    cleanup()
    vi.clearAllMocks()
})

describe("ExpiryNotifyPage", () => {
    it("renders live expiry overview table, aggregation radios, SMTP & TG settings, and submits cleanly", async () => {
        render(
            <MemoryRouter>
                <ExpiryNotifyPage />
            </MemoryRouter>,
        )

        expect(await screen.findByText("服务器到期聚合提醒中心")).toBeTruthy()
        expect(screen.getByText("HiNet-Nano")).toBeTruthy()
        expect(screen.getByText("DMIT")).toBeTruthy()
        expect(screen.getByText("¥30.94")).toBeTruthy()

        // Toggle password visibility button updates aria-pressed
        const showPassBtn = screen.getByRole("button", { name: "显示密码" })
        expect(showPassBtn.getAttribute("aria-pressed")).toBe("false")
        fireEvent.click(showPassBtn)
        expect(screen.getByRole("button", { name: "隐藏密码" }).getAttribute("aria-pressed")).toBe("true")

        // Switch aggregation trigger mode radio to daily_digest and submit
        const dailyRadio = screen.getByLabelText(/每日固定汇总/) as HTMLInputElement
        fireEvent.click(dailyRadio)
        expect(dailyRadio.checked).toBe(true)

        const saveBtn = screen.getByRole("button", { name: /保存到期提醒配置/ })
        fireEvent.click(saveBtn)

        await waitFor(() => {
            expect(mocks.updateExpiryNotifyConfig).toHaveBeenCalledTimes(1)
            expect(mocks.updateExpiryNotifyConfig.mock.calls[0][0].trigger_mode).toBe("daily_digest")
        })

        // Trigger email & telegram test buttons
        fireEvent.click(screen.getByRole("button", { name: /发送测试聚合邮件/ }))
        await waitFor(() => {
            expect(mocks.testExpiryNotifyEmail).toHaveBeenCalledTimes(1)
        })

        fireEvent.click(screen.getByRole("button", { name: /发送测试 TG 提醒/ }))
        await waitFor(() => {
            expect(mocks.testExpiryNotifyTelegram).toHaveBeenCalledTimes(1)
        })
    })
})

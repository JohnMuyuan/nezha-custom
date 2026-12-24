import { AlertRuleCard } from "@/components/alert-rule"
import { CycleAdjustments } from "@/components/cycle-adjustments"
import type { ModelAlertRule, ModelRule } from "@/types"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { MemoryRouter } from "react-router-dom"
import { afterEach, expect, test, vi } from "vitest"

const api = vi.hoisted(() => ({ createAlertRule: vi.fn(), updateAlertRule: vi.fn() }))
vi.mock("@/api/alert-rule", () => api)
vi.mock("@/hooks/useNotfication", () => ({ useNotification: () => ({ notifierGroup: [] }) }))
vi.mock("@/hooks/useServer", () => ({
    useServer: () => ({
        servers: [
            { id: 1, name: "edge" },
            { id: 2, name: "db" },
            { id: 3, name: "app" },
        ],
    }),
}))
vi.mock("react-i18next", () => ({
    initReactI18next: { type: "3rdParty", init: () => undefined },
    useTranslation: () => ({ t: (key: string) => key }),
}))
afterEach(() => {
    cleanup()
    vi.clearAllMocks()
})
test("only covered servers can be added and signed adjustments are stored in bytes", () => {
    const rule: ModelRule = {
        type: "transfer_all_cycle",
        cover: 1,
        ignore: { "1": true, "3": true },
        cycle_adjustments: { "1": { bytes: 1024 ** 3, period_start: "2025-01-01T00:00:00Z" } },
    }
    const change = vi.fn()
    const { rerender } = render(<CycleAdjustments rule={rule} onChange={change} />)
    expect(screen.queryByRole("option", { name: "db (#2)" })).toBeNull()
    expect(screen.getByRole("option", { name: "app (#3)" })).toBeTruthy()
    const input = screen.getByLabelText("edge (#1)") as HTMLInputElement
    expect(input.value).toBe("1")
    fireEvent.change(input, { target: { value: "-0.5" } })
    expect(change).toHaveBeenLastCalledWith({ "1": { bytes: -536870912 } })
    fireEvent.change(screen.getByRole("combobox"), { target: { value: "3" } })
    expect(change).toHaveBeenLastCalledWith({ ...rule.cycle_adjustments, "3": { bytes: 0 } })
    fireEvent.click(screen.getByText("Delete"))
    expect(change).toHaveBeenLastCalledWith({})
    rerender(
        <CycleAdjustments rule={{ ...rule, cover: 0, ignore: { "3": true } }} onChange={change} />,
    )
    expect(screen.getByRole("option", { name: "db (#2)" })).toBeTruthy()
    expect(screen.queryByRole("option", { name: "app (#3)" })).toBeNull()
})

test("keeps signed decimal input stable while the parent stores whole bytes", () => {
    const change = vi.fn()
    const original: ModelRule = {
        type: "transfer_all_cycle",
        cover: 0,
        cycle_adjustments: { "1": { bytes: 0 } },
    }
    const { rerender } = render(<CycleAdjustments rule={original} onChange={change} />)
    const input = screen.getByLabelText("edge (#1)") as HTMLInputElement
    for (const value of ["0", "0.1", "0.12", "0.125", "-0.3", "-0.30", "-0.305", ""]) {
        fireEvent.change(input, { target: { value } })
        const bytes = Math.round(Number(value) * 1024 ** 3)
        expect(change).toHaveBeenLastCalledWith({ "1": { bytes } })
        rerender(
            <CycleAdjustments
                rule={{ ...original, cycle_adjustments: { "1": { bytes } } }}
                onChange={change}
            />,
        )
        expect(input.value).toBe(value)
    }
    fireEvent.blur(input)
    for (const [bytes, expected] of [
        [107374182, "0.1"],
        [-322122547, "-0.3"],
        [1, "0.000000001"],
        [Number.MAX_SAFE_INTEGER, String(Number.MAX_SAFE_INTEGER / 1024 ** 3)],
    ] as const) {
        rerender(
            <CycleAdjustments
                rule={{ ...original, cycle_adjustments: { "1": { bytes } } }}
                onChange={change}
            />,
        )
        expect(Number(input.value)).toBe(Number(expected))
        expect(Math.round(Number(input.value) * 1024 ** 3)).toBe(bytes)
    }
})

const period = "2025-01-01T00:00:00Z"
const usage: ModelRule = {
    type: "transfer_all_cycle",
    cover: 0,
    cycle_start: period,
    cycle_unit: "month",
    cycle_interval: 1,
    cycle_adjustments: {
        "1": { bytes: 1024 ** 3, period_start: period },
        "2": { bytes: -512, period_start: period },
    },
}
// This fork replaces the upstream rule form with a wizard that picks servers from
// a list; the advanced JSON box is the common way to change a rule's scope.
test("the wizard edits adjustments and submits only those of covered servers", async () => {
    const data: ModelAlertRule = {
        id: 12,
        name: "Traffic",
        created_at: period,
        updated_at: period,
        enable: true,
        rules: [usage],
        notification_group_id: 0,
        trigger_mode: 0,
        fail_trigger_tasks: [],
        recover_trigger_tasks: [],
    }
    const mutate = vi.fn()
    render(
        <MemoryRouter>
            <AlertRuleCard data={data} mutate={mutate} />
        </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole("button"))
    fireEvent.change(screen.getByLabelText("edge (#1)"), { target: { value: "-0.5" } })
    const edited = { ...usage, cycle_adjustments: { ...usage.cycle_adjustments, "1": { bytes: -(1024 ** 3) / 2 } } }
    const advanced = await screen.findByDisplayValue(JSON.stringify([edited]))

    const selected = { ...edited, cover: 1, ignore: { "2": true, "3": true } }
    fireEvent.change(advanced, { target: { value: JSON.stringify([selected]) } })
    expect(screen.getByRole("status").textContent).toContain("edge (#1)")
    expect(screen.queryByLabelText("edge (#1)")).toBeNull()

    // An incomplete or malformed scope must not replace the rule being edited.
    fireEvent.change(advanced, { target: { value: '[{"type":"cpu","cover":7}]' } })
    expect(screen.getByLabelText("db (#2)")).toBeTruthy()
    fireEvent.change(advanced, { target: { value: JSON.stringify([selected]) } })

    fireEvent.submit(document.querySelector("form")!)
    await waitFor(() => expect(mutate).toHaveBeenCalledTimes(1))
    const [id, body] = api.updateAlertRule.mock.calls[0]
    expect(id).toBe(data.id)
    expect(body.rules).toEqual([
        { ...selected, cycle_adjustments: { "2": { bytes: -512, period_start: period } } },
    ])
})

import { QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CardUptimeBar } from "@/components/CardUptimeBar";
import { createTestQueryClient } from "@/test/utils";
import type {
	DailyOnlineSummaryDay,
	OnlineSummaryResponse,
	OnlineSummarySlot,
} from "@/types/nezha-api";

const apiMocks = vi.hoisted(() => ({
	fetchServerOnlineSummary: vi.fn(),
}));

vi.mock("@/lib/nezha-api", async (importOriginal) => {
	const actual = await importOriginal<typeof import("@/lib/nezha-api")>();
	return {
		...actual,
		fetchServerOnlineSummary: apiMocks.fetchServerOnlineSummary,
	};
});

function buildSampleSummary(): OnlineSummaryResponse {
	const daily: DailyOnlineSummaryDay[] = [];
	for (let i = 0; i < 30; i += 1) {
		const dayNum = String(i + 1).padStart(2, "0");
		if (i < 10) {
			daily.push({
				date: `2026-11-${dayNum}`,
				online_seconds: 0,
				tracked_seconds: 0,
			});
		} else if (i === 20) {
			daily.push({
				date: `2026-12-${dayNum}`,
				online_seconds: 83000,
				tracked_seconds: 86400,
			});
		} else if (i === 25) {
			daily.push({
				date: `2026-12-${dayNum}`,
				online_seconds: 40000,
				tracked_seconds: 86400,
			});
		} else {
			daily.push({
				date: `2026-12-${dayNum}`,
				online_seconds: 86400,
				tracked_seconds: 86400,
			});
		}
	}

	const slots: OnlineSummarySlot[] = [];
	const baseMs = Date.parse("2026-11-20T00:00:00Z");
	const stepMs = 12 * 3600 * 1000;
	for (let i = 0; i < 60; i += 1) {
		const start = new Date(baseMs + i * stepMs).toISOString();
		const end = new Date(baseMs + (i + 1) * stepMs).toISOString();
		if (i < 20) {
			slots.push({ start, end, online_seconds: 0, tracked_seconds: 0 });
		} else if (i === 40) {
			slots.push({ start, end, online_seconds: 41500, tracked_seconds: 43200 });
		} else if (i === 50) {
			slots.push({ start, end, online_seconds: 20000, tracked_seconds: 43200 });
		} else {
			slots.push({ start, end, online_seconds: 43200, tracked_seconds: 43200 });
		}
	}

	return {
		success: true,
		data: {
			days: 30,
			max_days: 90,
			slots: 60,
			timezone: "Asia/Shanghai",
			window_start: "2026-11-20T00:00:00Z",
			window_end: "2026-12-20T00:00:00Z",
			servers: {
				"7": {
					server_id: 7,
					online_rate: 97.12,
					total_online_seconds: 1678200,
					tracked_seconds: 1728000,
					tracked_days: 20,
					currently_online: true,
					daily,
					slots,
				},
			},
		},
	};
}

describe("CardUptimeBar", () => {
	beforeEach(() => {
		apiMocks.fetchServerOnlineSummary.mockReset();
		apiMocks.fetchServerOnlineSummary.mockResolvedValue(buildSampleSummary());
	});

	it("renders 60 fixed-count status slots, overall rate, and hover/keyboard tooltip", async () => {
		const client = createTestQueryClient();
		render(<CardUptimeBar serverId={7} />, {
			wrapper: ({ children }: { children: ReactNode }) => (
				<QueryClientProvider client={client}>{children}</QueryClientProvider>
			),
		});

		const bar = await screen.findByTestId("card-uptime-bar");
		expect(bar).toBeInTheDocument();
		expect(screen.getByTestId("card-uptime-rate")).toHaveTextContent("97.1%");
		expect(screen.getByText(/已统计 20 天/)).toBeInTheDocument();

		const pills = screen.getAllByTestId("card-uptime-pill");
		expect(pills).toHaveLength(60);
		expect(pills[0]).toHaveAttribute("data-status", "untracked");
		expect(pills[30]).toHaveAttribute("data-status", "healthy");
		expect(pills[40]).toHaveAttribute("data-status", "warn");
		expect(pills[50]).toHaveAttribute("data-status", "down");

		// Hover untracked slot
		fireEvent.mouseEnter(pills[0]);
		expect(screen.getByRole("tooltip")).toHaveTextContent("暂无统计记录");

		// Hover degraded slot
		fireEvent.mouseEnter(pills[40]);
		const tooltip = screen.getByRole("tooltip");
		expect(tooltip).toHaveTextContent("96.1%");

		// Keyboard navigation and Escape dismiss
		const slider = screen.getByRole("slider");
		fireEvent.keyDown(slider, { key: "ArrowRight" });
		expect(screen.getByRole("tooltip")).toHaveTextContent("100%");
		fireEvent.keyDown(slider, { key: "Escape" });
		expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
	});
});

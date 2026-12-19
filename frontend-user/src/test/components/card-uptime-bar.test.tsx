import { QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CardUptimeBar } from "@/components/CardUptimeBar";
import { createTestQueryClient } from "@/test/utils";
import type {
	DailyOnlineSummaryDay,
	OnlineSummaryResponse,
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

	return {
		success: true,
		data: {
			days: 30,
			max_days: 30,
			timezone: "Asia/Shanghai",
			window_start: "2026-11-20T00:00:00Z",
			window_end: "2026-12-19T00:00:00Z",
			servers: {
				"7": {
					server_id: 7,
					online_rate: 97.12,
					total_online_seconds: 1678200,
					tracked_seconds: 1728000,
					tracked_days: 20,
					currently_online: true,
					daily,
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

	it("renders 30 daily status pills, overall rate badge, and hover/keyboard tooltip", async () => {
		const client = createTestQueryClient();
		render(<CardUptimeBar serverId={7} />, {
			wrapper: ({ children }: { children: ReactNode }) => (
				<QueryClientProvider client={client}>{children}</QueryClientProvider>
			),
		});

		const bar = await screen.findByTestId("card-uptime-bar");
		expect(bar).toBeInTheDocument();
		expect(screen.getByTestId("card-uptime-rate")).toHaveTextContent("97.12%");
		expect(screen.getByText(/已统计 20 天/)).toBeInTheDocument();

		const pills = screen.getAllByTestId("card-uptime-pill");
		expect(pills).toHaveLength(30);
		expect(pills[0]).toHaveAttribute("data-status", "untracked");
		expect(pills[15]).toHaveAttribute("data-status", "healthy");
		expect(pills[20]).toHaveAttribute("data-status", "warn");
		expect(pills[25]).toHaveAttribute("data-status", "down");

		// Hover untracked day
		fireEvent.mouseEnter(pills[0]);
		expect(screen.getByRole("tooltip")).toHaveTextContent("暂无统计记录");

		// Hover degraded day
		fireEvent.mouseEnter(pills[20]);
		const tooltip = screen.getByRole("tooltip");
		expect(tooltip).toHaveTextContent("2026-12-21");
		expect(tooltip).toHaveTextContent("96.06%");

		// Keyboard navigation and Escape dismiss
		const slider = screen.getByRole("slider");
		fireEvent.keyDown(slider, { key: "ArrowRight" });
		expect(screen.getByRole("tooltip")).toHaveTextContent("2026-12-22");
		fireEvent.keyDown(slider, { key: "Escape" });
		expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
	});
});

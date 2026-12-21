import { useQuery } from "@tanstack/react-query";
import { memo, useId, useMemo, useState } from "react";
import { fetchServerOnlineSummary } from "@/lib/nezha-api";
import {
	FIXED_UPTIME_SLOTS,
	formatSlotRangeLabel,
	formatSlotStepLabel,
	panelDay,
} from "@/lib/online-history";
import { cn } from "@/lib/utils";
import type { ServerOnlineSummary } from "@/types/nezha-api";

const SUMMARY_DAYS = 30;
const SUMMARY_SLOTS = FIXED_UPTIME_SLOTS;

type CardUptimeBarItem = {
	key: string;
	label: string;
	online_seconds: number;
	tracked_seconds: number;
	rate: number | null;
};

function formatRate(rate: number | null): string {
	if (rate === null || !Number.isFinite(rate)) return "--";
	if (rate >= 99.95) return "100%";
	return `${rate.toFixed(1)}%`;
}

function formatCompactDuration(seconds: number): string {
	const s = Math.max(0, Math.floor(seconds));
	const hours = Math.floor(s / 3600);
	const mins = Math.floor((s % 3600) / 60);
	if (hours > 0 && mins > 0) return `${hours}h ${mins}m`;
	if (hours > 0) return `${hours}h`;
	if (mins > 0) return `${mins}m`;
	return `${s}s`;
}

function calcRate(onlineSec: number, trackedSec: number): number | null {
	if (!trackedSec || trackedSec <= 0) return null;
	return Math.min(100, Math.max(0, (onlineSec / trackedSec) * 100));
}

/** 对齐沉稳低饱和运维色板（#16965A / #C46E0A / #D63030），哑光纯色竖条 */
function getBarClass(rate: number | null): string {
	if (rate === null) {
		return "bg-stone-200/85 dark:bg-stone-800";
	}
	if (rate >= 99) {
		return "bg-[#16965A] dark:bg-[#1FA365]";
	}
	if (rate >= 95) {
		return "bg-[#C46E0A] dark:bg-[#D4801E]";
	}
	return "bg-[#D63030] dark:bg-[#DE4848]";
}

/** 悬浮提示内使用的低饱和语义文字色 */
function getRateTextClass(rate: number | null): string {
	if (rate === null) {
		return "text-muted-foreground";
	}
	if (rate >= 99) {
		return "text-[#16965A] dark:text-[#34C07C]";
	}
	if (rate >= 95) {
		return "text-[#C46E0A] dark:text-[#E5932E]";
	}
	return "text-[#D63030] dark:text-[#EA5B5B]";
}

export function useServerOnlineSummaryMap() {
	return useQuery({
		queryKey: ["server-online-summary", SUMMARY_DAYS, SUMMARY_SLOTS],
		queryFn: () => fetchServerOnlineSummary(SUMMARY_DAYS, SUMMARY_SLOTS),
		staleTime: 120_000,
		refetchInterval: 120_000,
		refetchIntervalInBackground: false,
		refetchOnWindowFocus: false,
		retry: false,
	});
}

export const CardUptimeBar = memo(function CardUptimeBar({
	serverId,
	compact = false,
}: {
	serverId: number;
	compact?: boolean;
}) {
	const { data } = useServerOnlineSummaryMap();
	const summary: ServerOnlineSummary | undefined =
		data?.data?.servers?.[String(serverId)];
	const tz = data?.data?.timezone;
	const windowDays = data?.data?.days ?? SUMMARY_DAYS;
	const tooltipId = useId();
	const [activeIdx, setActiveIdx] = useState<number | null>(null);

	const items = useMemo<CardUptimeBarItem[]>(() => {
		if (!summary) return [];
		if (summary.slots && summary.slots.length > 0) {
			return summary.slots.map((slot, index) => {
				const start = panelDay(slot.start, tz);
				const end = panelDay(slot.end, tz);
				return {
					key: `${slot.start}-${index}`,
					label: formatSlotRangeLabel(start, end),
					online_seconds: slot.online_seconds,
					tracked_seconds: slot.tracked_seconds,
					rate: calcRate(slot.online_seconds, slot.tracked_seconds),
				};
			});
		}
		return (summary.daily ?? []).map((day) => ({
			key: day.date,
			label: day.date,
			online_seconds: day.online_seconds,
			tracked_seconds: day.tracked_seconds,
			rate: calcRate(day.online_seconds, day.tracked_seconds),
		}));
	}, [summary, tz]);

	if (!summary || items.length === 0) {
		return null;
	}

	const activeItem =
		activeIdx !== null && activeIdx >= 0 && activeIdx < items.length
			? items[activeIdx]
			: null;
	const activeOfflineSec =
		activeItem && activeItem.tracked_seconds > activeItem.online_seconds
			? activeItem.tracked_seconds - activeItem.online_seconds
			: 0;
	const anchorPercent =
		activeIdx !== null
			? Math.min(84, Math.max(16, ((activeIdx + 0.5) / items.length) * 100))
			: 50;

	const rateText = formatRate(summary.online_rate);
	const stepLabel =
		summary.slots && summary.slots.length > 0
			? formatSlotStepLabel(windowDays * 86400, items.length)
			: null;
	const trackedHint =
		summary.tracked_days > 0 && summary.tracked_days < windowDays
			? `已统计 ${summary.tracked_days} 天`
			: stepLabel;

	const sliderBars = (
		<div
			role="slider"
			tabIndex={0}
			aria-label={`近${windowDays}天在线率 ${rateText}`}
			aria-valuemin={1}
			aria-valuemax={items.length}
			aria-valuenow={(activeIdx ?? items.length - 1) + 1}
			aria-valuetext={
				activeItem
					? `${activeItem.label} ${activeItem.rate === null ? "暂无统计记录" : formatRate(activeItem.rate)}`
					: `近${windowDays}天在线率 ${rateText}`
			}
			aria-describedby={activeItem ? tooltipId : undefined}
			className={cn(
				"flex items-center rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary",
				compact
					? "w-[300px] shrink-0 gap-[1.5px]"
					: "w-full gap-[1.5px] sm:gap-[3px]",
			)}
			onFocus={() => {
				if (activeIdx === null) setActiveIdx(items.length - 1);
			}}
			onBlur={() => setActiveIdx(null)}
			onKeyDown={(e) => {
				if (e.key === "Escape") {
					e.stopPropagation();
					setActiveIdx(null);
					return;
				}
				if (e.key === "ArrowLeft") {
					e.preventDefault();
					e.stopPropagation();
					setActiveIdx((prev) =>
						prev === null ? items.length - 1 : Math.max(0, prev - 1),
					);
					return;
				}
				if (e.key === "ArrowRight") {
					e.preventDefault();
					e.stopPropagation();
					setActiveIdx((prev) =>
						prev === null ? 0 : Math.min(items.length - 1, prev + 1),
					);
				}
			}}
		>
			{items.map((item, idx) => {
				const isActive = activeIdx === idx;
				return (
					<span
						key={item.key}
						data-testid="card-uptime-pill"
						data-status={
							item.rate === null
								? "untracked"
								: item.rate >= 99
									? "healthy"
									: item.rate >= 95
										? "warn"
										: "down"
						}
						onMouseEnter={() => setActiveIdx(idx)}
						onPointerDown={(e) => {
							if (e.pointerType === "touch") {
								e.stopPropagation();
								setActiveIdx((prev) => (prev === idx ? null : idx));
							}
						}}
						className={cn(
							"flex-1 rounded-[1.5px] transition-transform duration-150 motion-reduce:transition-none",
							compact ? "h-[16px]" : "h-[18px] sm:h-[20px]",
							getBarClass(item.rate),
							isActive && "scale-y-115 brightness-110 ring-1 ring-foreground/30",
						)}
					/>
				);
			})}
		</div>
	);

	return (
		<div
			data-testid="card-uptime-bar"
			className={cn(
				"relative w-full border-t border-stone-100 pt-2 dark:border-stone-800/80",
				compact && "flex items-center justify-between gap-3 pt-1.5",
			)}
			onMouseLeave={() => setActiveIdx(null)}
		>
			{!compact ? (
				<div className="mb-1.5 flex items-center justify-between gap-2 text-xs leading-none">
					<span className="text-[11px] text-muted-foreground">
						{windowDays}天在线率
						{trackedHint && (
							<span className="ml-1 text-[10px] opacity-75">· {trackedHint}</span>
						)}
					</span>
					<span
						data-testid="card-uptime-rate"
						className={cn(
							"shrink-0 font-mono text-xs font-semibold tabular-nums leading-none",
							summary.online_rate === null
								? "text-muted-foreground"
								: "text-foreground",
						)}
					>
						{rateText}
					</span>
				</div>
			) : (
				<span className="text-[11px] text-muted-foreground">
					{windowDays}天在线率
					{trackedHint && (
						<span className="ml-1 text-[10px] opacity-75">· {trackedHint}</span>
					)}
				</span>
			)}

			{activeItem && (
				<div
					id={tooltipId}
					role="tooltip"
					style={{ left: `${anchorPercent}%` }}
					className="pointer-events-auto absolute bottom-full z-30 mb-2 -translate-x-1/2 whitespace-nowrap rounded-[10px] border border-border bg-popover px-3 py-2 text-xs text-popover-foreground shadow-lg"
					onClick={(e) => e.stopPropagation()}
				>
					<p className="mb-1 font-medium tabular-nums text-foreground">
						{activeItem.label}
					</p>
					{activeItem.rate === null ? (
						<p className="text-[11px] text-muted-foreground">暂无统计记录</p>
					) : (
						<div className="space-y-0.5 text-[11px] tabular-nums">
							<div className="flex items-center justify-between gap-3">
								<span className="text-muted-foreground">在线率:</span>
								<span
									className={cn(
										"font-semibold",
										getRateTextClass(activeItem.rate),
									)}
								>
									{formatRate(activeItem.rate)}
								</span>
							</div>
							<div className="flex items-center justify-between gap-3">
								<span className="text-muted-foreground">在线时长:</span>
								<span className="font-medium text-foreground">
									{formatCompactDuration(activeItem.online_seconds)}
									{activeOfflineSec >= 60
										? ` · 离 ${formatCompactDuration(activeOfflineSec)}`
										: ""}
								</span>
							</div>
						</div>
					)}
				</div>
			)}

			{compact ? (
				<div className="flex items-center gap-3">
					{sliderBars}
					<span
						data-testid="card-uptime-rate"
						className={cn(
							"w-12 shrink-0 text-right font-mono text-xs font-semibold tabular-nums leading-none",
							summary.online_rate === null
								? "text-muted-foreground"
								: "text-foreground",
						)}
					>
						{rateText}
					</span>
				</div>
			) : (
				sliderBars
			)}
		</div>
	);
});

import { useQuery } from "@tanstack/react-query";
import { memo, useId, useState } from "react";
import { fetchServerOnlineSummary } from "@/lib/nezha-api";
import { cn } from "@/lib/utils";
import type {
	DailyOnlineSummaryDay,
	ServerOnlineSummary,
} from "@/types/nezha-api";

const SUMMARY_DAYS = 30;

function formatRate(rate: number | null): string {
	if (rate === null || !Number.isFinite(rate)) return "--";
	if (rate >= 99.995) return "100%";
	return `${rate.toFixed(2)}%`;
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

function getDayRate(day: DailyOnlineSummaryDay): number | null {
	if (!day.tracked_seconds || day.tracked_seconds <= 0) return null;
	return Math.min(100, Math.max(0, (day.online_seconds / day.tracked_seconds) * 100));
}

function getPillColorClass(rate: number | null): string {
	if (rate === null) {
		return "bg-stone-200/90 dark:bg-stone-700/55";
	}
	if (rate >= 99) {
		return "bg-emerald-400 dark:bg-emerald-500";
	}
	if (rate >= 95) {
		return "bg-amber-400 dark:bg-amber-400";
	}
	if (rate >= 80) {
		return "bg-orange-400 dark:bg-orange-500";
	}
	return "bg-rose-500 dark:bg-rose-500";
}

function getBadgeToneClass(rate: number | null): string {
	if (rate === null) {
		return "bg-stone-500/10 text-muted-foreground";
	}
	if (rate >= 99) {
		return "bg-emerald-500/12 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-400";
	}
	if (rate >= 95) {
		return "bg-amber-500/15 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300";
	}
	if (rate >= 80) {
		return "bg-orange-500/15 text-orange-700 dark:bg-orange-500/15 dark:text-orange-300";
	}
	return "bg-rose-500/15 text-rose-700 dark:bg-rose-500/15 dark:text-rose-400";
}

export function useServerOnlineSummaryMap() {
	return useQuery({
		queryKey: ["server-online-summary", SUMMARY_DAYS],
		queryFn: () => fetchServerOnlineSummary(SUMMARY_DAYS),
		staleTime: 60_000,
		refetchInterval: 60_000,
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
	const tooltipId = useId();
	const [activeIdx, setActiveIdx] = useState<number | null>(null);

	if (!summary?.daily || summary.daily.length === 0) {
		return null;
	}

	const daily = summary.daily;
	const activeDay =
		activeIdx !== null && activeIdx >= 0 && activeIdx < daily.length
			? daily[activeIdx]
			: null;
	const activeDayRate = activeDay ? getDayRate(activeDay) : null;
	const activeOfflineSec =
		activeDay && activeDay.tracked_seconds > activeDay.online_seconds
			? activeDay.tracked_seconds - activeDay.online_seconds
			: 0;
	const anchorPercent =
		activeIdx !== null
			? Math.min(86, Math.max(14, ((activeIdx + 0.5) / daily.length) * 100))
			: 50;

	const rateText = formatRate(summary.online_rate);
	const trackedHint =
		summary.tracked_days > 0 && summary.tracked_days < daily.length
			? `已统计 ${summary.tracked_days} 天`
			: null;

	return (
		<div
			data-testid="card-uptime-bar"
			className={cn(
				"relative w-full border-t border-stone-200/70 pt-2 dark:border-stone-800/80",
				compact && "pt-1.5",
			)}
			onMouseLeave={() => setActiveIdx(null)}
		>
			<div className="mb-1.5 flex items-center justify-between gap-2 text-[11px] leading-none">
				<div className="flex min-w-0 items-center gap-1.5 text-muted-foreground">
					<span className="font-medium text-foreground/75">
						{daily.length}天在线率
					</span>
					{trackedHint && (
						<span className="truncate text-[10px] text-muted-foreground/80">
							· {trackedHint}
						</span>
					)}
				</div>
				<span
					data-testid="card-uptime-rate"
					className={cn(
						"shrink-0 rounded-md px-1.5 py-0.5 font-mono text-[11px] font-semibold tabular-nums leading-none",
						getBadgeToneClass(summary.online_rate),
					)}
				>
					{rateText}
				</span>
			</div>

			{activeDay && (
				<div
					id={tooltipId}
					role="tooltip"
					style={{ left: `${anchorPercent}%` }}
					className="pointer-events-auto absolute bottom-full z-30 mb-1.5 -translate-x-1/2 whitespace-nowrap rounded-lg border border-border/80 bg-popover px-2.5 py-1.5 text-[11px] text-popover-foreground shadow-md"
					onClick={(e) => e.stopPropagation()}
				>
					<div className="flex items-center gap-2 font-mono tabular-nums">
						<span className="font-semibold text-foreground">
							{activeDay.date}
						</span>
						{activeDayRate === null ? (
							<span className="text-muted-foreground">暂无统计记录</span>
						) : (
							<span
								className={cn(
									"rounded px-1 py-0.5 text-[10px] font-semibold leading-none",
									getBadgeToneClass(activeDayRate),
								)}
							>
								{formatRate(activeDayRate)}
							</span>
						)}
					</div>
					{activeDayRate !== null && (
						<div className="mt-0.5 text-[10px] text-muted-foreground tabular-nums">
							在线 {formatCompactDuration(activeDay.online_seconds)}
							{activeOfflineSec >= 60
								? ` · 离线 ${formatCompactDuration(activeOfflineSec)}`
								: ""}
						</div>
					)}
				</div>
			)}

			<div
				role="slider"
				tabIndex={0}
				aria-label={`近${daily.length}天在线率 ${rateText}`}
				aria-valuemin={1}
				aria-valuemax={daily.length}
				aria-valuenow={(activeIdx ?? daily.length - 1) + 1}
				aria-valuetext={
					activeDay
						? `${activeDay.date} ${activeDayRate === null ? "暂无统计记录" : formatRate(activeDayRate)}`
						: `近${daily.length}天在线率 ${rateText}`
				}
				aria-describedby={activeDay ? tooltipId : undefined}
				className="flex w-full items-center gap-[2px] rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary sm:gap-[3px]"
				onFocus={() => {
					if (activeIdx === null) setActiveIdx(daily.length - 1);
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
							prev === null ? daily.length - 1 : Math.max(0, prev - 1),
						);
						return;
					}
					if (e.key === "ArrowRight") {
						e.preventDefault();
						e.stopPropagation();
						setActiveIdx((prev) =>
							prev === null ? 0 : Math.min(daily.length - 1, prev + 1),
						);
					}
				}}
			>
				{daily.map((day, idx) => {
					const dayRate = getDayRate(day);
					const isActive = activeIdx === idx;
					return (
						<span
							key={day.date}
							data-testid="card-uptime-pill"
							data-status={
								dayRate === null
									? "untracked"
									: dayRate >= 99
										? "healthy"
										: dayRate >= 95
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
								"flex-1 rounded-full transition-transform duration-150 motion-reduce:transition-none",
								compact ? "h-[14px]" : "h-[18px]",
								getPillColorClass(dayRate),
								isActive && "scale-y-115 brightness-105 ring-1 ring-foreground/25",
							)}
						/>
					);
				})}
			</div>
		</div>
	);
});

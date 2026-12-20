import {
	Maximize2,
	RotateCcw,
	ZoomIn,
	ZoomOut,
} from "lucide-react";
import { useMemo, useState } from "react";
import {
	Area,
	AreaChart,
	Brush,
	CartesianGrid,
	Line,
	LineChart,
	ReferenceArea,
	XAxis,
	YAxis,
} from "recharts";
import ChartSkeleton from "@/components/loading/ChartSkeleton";
import {
	type ChartConfig,
	ChartContainer,
	ChartTooltip,
	ChartTooltipContent,
} from "@/components/ui/chart";
import {
	Dialog,
	DialogContent,
	DialogDescription,
	DialogHeader,
	DialogTitle,
} from "@/components/ui/dialog";
import type { ChartPeriod } from "@/hooks/use-metric-history";
import { cn, formatRelativeTime, formatTime } from "@/lib/utils";
import { PeriodSelector } from "./PeriodSelector";

export interface MetricZoomSeriesDef {
	dataKey: string;
	label: string;
	color: string;
	type?: "step" | "linear" | "monotone";
	formatValue: (value: number) => string;
}

export interface MetricChartZoomControls {
	onPeriodChange?: (period: ChartPeriod) => void;
	isLogin?: boolean;
	isTsdbEnabled?: boolean;
}

export function ChartExpandButton({
	onClick,
	label,
}: {
	onClick: () => void;
	label: string;
}) {
	return (
		<button
			type="button"
			data-testid="chart-expand-btn"
			onClick={(e) => {
				e.stopPropagation();
				onClick();
			}}
			title={`放大查看${label}曲线`}
			aria-label={`放大查看${label}曲线`}
			className="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted-foreground/70 transition-colors hover:bg-stone-100 hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-primary dark:hover:bg-stone-800"
		>
			<Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
		</button>
	);
}

interface MetricChartZoomDialogProps<T extends { timeStamp: string }> {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	title: string;
	subtitle?: string;
	data: T[];
	isLoading?: boolean;
	chartKind: "area" | "line";
	series: MetricZoomSeriesDef[];
	yDomain?: [number | "auto" | "dataMin", number | "auto" | "dataMax"];
	yTickFormatter?: (value: number) => string;
	canAutoScaleY?: boolean;
	period?: ChartPeriod;
	onPeriodChange?: (period: ChartPeriod) => void;
	isLogin?: boolean;
	isTsdbEnabled?: boolean;
}

type MouseState = {
	activeLabel?: string | number;
	activeTooltipIndex?: number | string | null;
};

export function MetricChartZoomDialog<T extends { timeStamp: string }>({
	open,
	onOpenChange,
	title,
	subtitle,
	data,
	isLoading = false,
	chartKind,
	series,
	yDomain,
	yTickFormatter,
	canAutoScaleY = false,
	period,
	onPeriodChange,
	isLogin = true,
	isTsdbEnabled = true,
}: MetricChartZoomDialogProps<T>) {
	const [zoomRange, setZoomRange] = useState<{
		startIndex: number;
		endIndex: number;
	} | null>(null);
	const [dragStartLabel, setDragStartLabel] = useState<string | null>(null);
	const [dragEndLabel, setDragEndLabel] = useState<string | null>(null);
	const [autoScaleY, setAutoScaleY] = useState(false);

	// 切换时间周期或关闭弹窗时重置局部缩放
	const resetKey = `${period ?? ""}:${open}`;
	const [prevResetKey, setPrevResetKey] = useState(resetKey);
	if (prevResetKey !== resetKey) {
		setPrevResetKey(resetKey);
		setZoomRange(null);
		setDragStartLabel(null);
		setDragEndLabel(null);
	}

	const safeRange = useMemo(() => {
		if (data.length === 0) return null;
		const maxIdx = data.length - 1;
		if (!zoomRange) {
			return { startIndex: 0, endIndex: maxIdx };
		}
		const start = Math.max(0, Math.min(zoomRange.startIndex, maxIdx));
		const end = Math.max(start, Math.min(zoomRange.endIndex, maxIdx));
		return { startIndex: start, endIndex: end };
	}, [data.length, zoomRange]);

	const isZoomed =
		safeRange !== null &&
		data.length > 1 &&
		(safeRange.startIndex > 0 || safeRange.endIndex < data.length - 1);

	const visibleSlice = useMemo(() => {
		if (!safeRange || data.length === 0) return [];
		return data.slice(safeRange.startIndex, safeRange.endIndex + 1);
	}, [data, safeRange]);

	const seriesStats = useMemo(() => {
		return series.map((s) => {
			const values: number[] = [];
			for (const point of visibleSlice) {
				const raw = (point as Record<string, unknown>)[s.dataKey];
				if (typeof raw === "number" && Number.isFinite(raw)) {
					values.push(raw);
				}
			}
			if (values.length === 0) {
				return {
					...s,
					latest: null as number | null,
					min: null as number | null,
					avg: null as number | null,
					max: null as number | null,
				};
			}
			let min = values[0];
			let max = values[0];
			let sum = 0;
			for (const v of values) {
				if (v < min) min = v;
				if (v > max) max = v;
				sum += v;
			}
			return {
				...s,
				latest: values[values.length - 1],
				min,
				avg: sum / values.length,
				max,
			};
		});
	}, [series, visibleSlice]);

	const chartConfig = useMemo(() => {
		const cfg: ChartConfig = {};
		for (const s of series) {
			cfg[s.dataKey] = { label: s.label, color: s.color };
		}
		return cfg;
	}, [series]);

	const seriesByKey = useMemo(() => {
		const map = new Map<string, MetricZoomSeriesDef>();
		for (const s of series) {
			map.set(s.dataKey, s);
		}
		return map;
	}, [series]);

	const handleZoomStep = (direction: "in" | "out") => {
		if (!safeRange || data.length < 4) return;
		const { startIndex, endIndex } = safeRange;
		const span = endIndex - startIndex;
		if (direction === "in") {
			if (span <= 3) return;
			const step = Math.max(1, Math.floor(span * 0.2));
			const nextStart = Math.min(startIndex + step, endIndex - 2);
			const nextEnd = Math.max(endIndex - step, nextStart + 2);
			setZoomRange({ startIndex: nextStart, endIndex: nextEnd });
		} else {
			const step = Math.max(2, Math.floor(span * 0.35));
			const nextStart = Math.max(0, startIndex - step);
			const nextEnd = Math.min(data.length - 1, endIndex + step);
			if (nextStart === 0 && nextEnd === data.length - 1) {
				setZoomRange(null);
			} else {
				setZoomRange({ startIndex: nextStart, endIndex: nextEnd });
			}
		}
	};

	const handleMouseDown = (state: MouseState) => {
		if (state?.activeLabel == null) return;
		const label = String(state.activeLabel);
		setDragStartLabel(label);
		setDragEndLabel(label);
	};

	const handleMouseMove = (state: MouseState) => {
		if (!dragStartLabel || state?.activeLabel == null) return;
		setDragEndLabel(String(state.activeLabel));
	};

	const handleMouseUp = () => {
		if (!dragStartLabel || !dragEndLabel) {
			setDragStartLabel(null);
			setDragEndLabel(null);
			return;
		}
		if (dragStartLabel !== dragEndLabel) {
			const idxA = data.findIndex((d) => d.timeStamp === dragStartLabel);
			const idxB = data.findIndex((d) => d.timeStamp === dragEndLabel);
			if (idxA !== -1 && idxB !== -1) {
				const start = Math.min(idxA, idxB);
				const end = Math.max(idxA, idxB);
				if (end - start >= 1) {
					setZoomRange({ startIndex: start, endIndex: end });
				}
			}
		}
		setDragStartLabel(null);
		setDragEndLabel(null);
	};

	const effectiveYDomain =
		canAutoScaleY && autoScaleY ? (["auto", "auto"] as const) : yDomain;

	const visibleTimeRangeText = useMemo(() => {
		if (visibleSlice.length === 0) return "";
		const firstTs = Number(visibleSlice[0].timeStamp);
		const lastTs = Number(visibleSlice[visibleSlice.length - 1].timeStamp);
		if (!Number.isFinite(firstTs) || !Number.isFinite(lastTs)) return "";
		return `${formatTime(firstTs)} – ${formatTime(lastTs)} · ${visibleSlice.length} 个采样点`;
	}, [visibleSlice]);

	if (!open) return null;

	const sharedChartProps = {
		accessibilityLayer: true,
		data,
		margin: { top: 16, left: 10, right: 16, bottom: 8 },
		onMouseDown: handleMouseDown,
		onMouseMove: handleMouseMove,
		onMouseUp: handleMouseUp,
		onMouseLeave: () => {
			if (dragStartLabel) {
				setDragStartLabel(null);
				setDragEndLabel(null);
			}
		},
	};

	const chartBody = (
		<>
			<CartesianGrid
				vertical={false}
				strokeDasharray="3 3"
				strokeOpacity={0.45}
			/>
			<XAxis
				dataKey="timeStamp"
				tickLine={true}
				tickSize={3}
				axisLine={false}
				tickMargin={8}
				minTickGap={60}
				tickFormatter={(value) => formatRelativeTime(value)}
			/>
			<YAxis
				tickLine={false}
				axisLine={false}
				width={56}
				domain={effectiveYDomain as [number | "auto", number | "auto"]}
				tickFormatter={yTickFormatter}
			/>
			<ChartTooltip
				isAnimationActive={false}
				content={
					<ChartTooltipContent
						indicator="dot"
						labelFormatter={(_, payload) =>
							formatTime(Number(payload[0]?.payload?.timeStamp))
						}
						formatter={(value, name) => {
							const def = seriesByKey.get(String(name));
							const numeric = Number(value);
							return (
								<div className="flex flex-1 items-center justify-between gap-4 leading-none">
									<span className="text-muted-foreground">
										{def?.label ?? String(name)}
									</span>
									<span className="font-medium text-foreground tabular-nums">
										{def && Number.isFinite(numeric)
											? def.formatValue(numeric)
											: String(value)}
									</span>
								</div>
							);
						}}
					/>
				}
			/>
			{series.map((s) =>
				chartKind === "area" ? (
					<Area
						key={s.dataKey}
						isAnimationActive={false}
						dataKey={s.dataKey}
						type={s.type ?? "step"}
						fill={s.color}
						fillOpacity={0.22}
						stroke={s.color}
						strokeWidth={1.75}
						activeDot={{ r: 3.5, strokeWidth: 0 }}
					/>
				) : (
					<Line
						key={s.dataKey}
						isAnimationActive={false}
						dataKey={s.dataKey}
						type={s.type ?? "linear"}
						stroke={s.color}
						strokeWidth={1.75}
						dot={false}
						activeDot={{ r: 3.5, strokeWidth: 0 }}
					/>
				),
			)}
			{dragStartLabel && dragEndLabel && dragStartLabel !== dragEndLabel && (
				<ReferenceArea
					x1={dragStartLabel}
					x2={dragEndLabel}
					strokeOpacity={0.35}
					fill="hsl(var(--foreground))"
					fillOpacity={0.09}
				/>
			)}
			{data.length > 2 && safeRange && (
				<Brush
					dataKey="timeStamp"
					height={28}
					travellerWidth={8}
					stroke="hsl(var(--muted-foreground))"
					fill="hsl(var(--muted))"
					tickFormatter={(value) => formatRelativeTime(value)}
					startIndex={safeRange.startIndex}
					endIndex={safeRange.endIndex}
					onChange={(range) => {
						if (
							typeof range?.startIndex === "number" &&
							typeof range?.endIndex === "number"
						) {
							if (
								range.startIndex === 0 &&
								range.endIndex === data.length - 1
							) {
								setZoomRange(null);
							} else {
								setZoomRange({
									startIndex: range.startIndex,
									endIndex: range.endIndex,
								});
							}
						}
					}}
				/>
			)}
		</>
	);

	return (
		<Dialog open={open} onOpenChange={onOpenChange}>
			<DialogContent
				data-testid="metric-zoom-dialog"
				className="w-[95vw] max-w-4xl gap-4 rounded-2xl border-stone-200 p-4 sm:p-6 dark:border-stone-800"
			>
				<DialogHeader className="space-y-1 pr-6 text-left">
					<div className="flex flex-wrap items-baseline justify-between gap-2">
						<div className="flex flex-wrap items-baseline gap-2">
							<DialogTitle className="text-base font-semibold sm:text-lg">
								{title}
							</DialogTitle>
							{subtitle && (
								<span className="text-xs text-muted-foreground tabular-nums">
									{subtitle}
								</span>
							)}
						</div>
					</div>
					<DialogDescription className="text-xs text-muted-foreground tabular-nums">
						{visibleTimeRangeText ||
							"按住鼠标左键拖拽可框选局部区间放大，或拖动底部滑块精细浏览"}
					</DialogDescription>
				</DialogHeader>

				{/* Controls: Period selector + Zoom buttons */}
				<div className="flex flex-wrap items-center justify-between gap-2">
					{period && onPeriodChange ? (
						<div className="[&>div]:mb-0 [&>div]:mt-0">
							<PeriodSelector
								selectedPeriod={period}
								onPeriodChange={onPeriodChange}
								isLogin={isLogin}
								isTsdbEnabled={isTsdbEnabled}
							/>
						</div>
					) : (
						<div />
					)}

					<div className="flex flex-wrap items-center gap-1.5">
						{canAutoScaleY && (
							<button
								type="button"
								aria-pressed={autoScaleY}
								onClick={() => setAutoScaleY((v) => !v)}
								className={cn(
									"inline-flex cursor-pointer items-center gap-1 rounded-full border px-2.5 py-1 text-xs font-medium transition-colors",
									autoScaleY
										? "border-stone-400 bg-stone-100 text-foreground dark:border-stone-600 dark:bg-stone-800"
										: "border-stone-200 bg-card text-muted-foreground hover:text-foreground dark:border-stone-800",
								)}
							>
								Y 轴自适应
							</button>
						)}
						<button
							type="button"
							onClick={() => handleZoomStep("in")}
							disabled={data.length < 4}
							title="放大时间区间"
							className="inline-flex cursor-pointer items-center gap-1 rounded-full border border-stone-200 bg-card px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-40 dark:border-stone-800 dark:hover:bg-stone-900"
						>
							<ZoomIn className="h-3.5 w-3.5" aria-hidden="true" />
							放大
						</button>
						<button
							type="button"
							onClick={() => handleZoomStep("out")}
							disabled={!isZoomed}
							title="缩小时间区间"
							className="inline-flex cursor-pointer items-center gap-1 rounded-full border border-stone-200 bg-card px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-40 dark:border-stone-800 dark:hover:bg-stone-900"
						>
							<ZoomOut className="h-3.5 w-3.5" aria-hidden="true" />
							缩小
						</button>
						{isZoomed && (
							<button
								type="button"
								data-testid="metric-zoom-reset"
								onClick={() => setZoomRange(null)}
								className="inline-flex cursor-pointer items-center gap-1 rounded-full border border-stone-300 bg-stone-100 px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-stone-200/80 dark:border-stone-700 dark:bg-stone-800 dark:hover:bg-stone-700"
							>
								<RotateCcw className="h-3 w-3" aria-hidden="true" />
								重置缩放
							</button>
						)}
					</div>
				</div>

				{/* Current viewport summary strip */}
				<div className="flex flex-wrap items-center gap-x-5 gap-y-2 rounded-xl border border-stone-200/80 bg-stone-50/60 px-3.5 py-2.5 text-xs tabular-nums dark:border-stone-800 dark:bg-stone-900/40">
					{seriesStats.map((stat) => (
						<div key={stat.dataKey} className="flex flex-wrap items-center gap-3">
							<span className="inline-flex items-center gap-1.5 font-medium text-foreground">
								<span
									className="size-2 rounded-full"
									style={{ backgroundColor: stat.color }}
								/>
								{stat.label}
							</span>
							<span className="text-muted-foreground">
								当前{" "}
								<strong className="font-semibold text-foreground">
									{stat.latest != null ? stat.formatValue(stat.latest) : "—"}
								</strong>
							</span>
							<span className="text-muted-foreground">
								最低{" "}
								<strong className="font-semibold text-foreground">
									{stat.min != null ? stat.formatValue(stat.min) : "—"}
								</strong>
							</span>
							<span className="text-muted-foreground">
								平均{" "}
								<strong className="font-semibold text-foreground">
									{stat.avg != null ? stat.formatValue(stat.avg) : "—"}
								</strong>
							</span>
							<span className="text-muted-foreground">
								最高{" "}
								<strong className="font-semibold text-foreground">
									{stat.max != null ? stat.formatValue(stat.max) : "—"}
								</strong>
							</span>
						</div>
					))}
				</div>

				{/* Enlarged Zoomable Chart */}
				<div
					className="select-none rounded-xl border border-stone-200/80 bg-card p-2 sm:p-3 dark:border-stone-800"
					onDoubleClick={() => {
						if (isZoomed) setZoomRange(null);
					}}
				>
					<ChartContainer
						config={chartConfig}
						className="aspect-auto h-[320px] w-full sm:h-[400px]"
					>
						{isLoading ? (
							<ChartSkeleton />
						) : chartKind === "area" ? (
							<AreaChart {...sharedChartProps}>{chartBody}</AreaChart>
						) : (
							<LineChart {...sharedChartProps}>{chartBody}</LineChart>
						)}
					</ChartContainer>
				</div>

				<p className="text-[11px] text-muted-foreground">
					提示：在曲线上按住左键拖拽可框选放大局部时段，拖动底部时间滑块可微调视野；双击图表区域或点击「重置缩放」还原全景。
				</p>
			</DialogContent>
		</Dialog>
	);
}

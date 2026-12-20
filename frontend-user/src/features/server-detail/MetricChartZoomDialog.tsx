import { Maximize2, RotateCcw, ZoomIn, ZoomOut } from "lucide-react";
import {
	memo,
	type PointerEvent as ReactPointerEvent,
	useCallback,
	useEffect,
	useMemo,
	useRef,
	useState,
} from "react";
import {
	Area,
	AreaChart,
	CartesianGrid,
	Line,
	LineChart,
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
import { useMediaQuery } from "@/hooks/use-media-query";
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
			className="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted-foreground/75 transition-colors hover:bg-stone-100 hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-primary sm:h-6 sm:w-6 dark:hover:bg-stone-800"
		>
			<Maximize2 className="h-3.5 w-3.5" aria-hidden="true" />
		</button>
	);
}

const MAX_RENDER_POINTS = 360;
const PLOT_RIGHT_PAD = 16;

/**
 * 峰谷保留降采样（Min-Max Decimation）：
 * 当视野采样点超过 maxPoints（如 1 天 2879 点）时，按桶保留每段最小值和最大值点，
 * 既 100% 保留尖峰/低谷不失真，又把 SVG 顶点数压到 <=360，确保缩放拖拽稳定 60fps。
 */
function downsampleMinMax<T extends { timeStamp: string }>(
	slice: T[],
	maxPoints: number,
	dataKeys: string[],
): T[] {
	if (slice.length <= maxPoints || dataKeys.length === 0) {
		return slice;
	}
	const primaryKey = dataKeys[0];
	const bucketCount = Math.max(2, Math.floor((maxPoints - 2) / 2));
	const innerLen = slice.length - 2;
	const bucketSize = innerLen / bucketCount;
	const result: T[] = [slice[0]];

	for (let b = 0; b < bucketCount; b += 1) {
		const start = 1 + Math.floor(b * bucketSize);
		const end = Math.min(
			slice.length - 1,
			1 + Math.floor((b + 1) * bucketSize),
		);
		if (start >= end) continue;

		let minIdx = start;
		let maxIdx = start;
		let minVal = Number.POSITIVE_INFINITY;
		let maxVal = Number.NEGATIVE_INFINITY;

		for (let i = start; i < end; i += 1) {
			const raw = (slice[i] as Record<string, unknown>)[primaryKey];
			const val = typeof raw === "number" && Number.isFinite(raw) ? raw : 0;
			if (val < minVal) {
				minVal = val;
				minIdx = i;
			}
			if (val > maxVal) {
				maxVal = val;
				maxIdx = i;
			}
		}

		if (minIdx === maxIdx) {
			result.push(slice[minIdx]);
		} else if (minIdx < maxIdx) {
			result.push(slice[minIdx], slice[maxIdx]);
		} else {
			result.push(slice[maxIdx], slice[minIdx]);
		}
	}

	result.push(slice[slice.length - 1]);
	return result;
}

/** 独立记忆化的曲线画布，拖拽选框更新时零重渲染 */
const MemoZoomPlot = memo(function MemoZoomPlot<
	T extends { timeStamp: string },
>({
	data,
	chartConfig,
	chartKind,
	series,
	yDomain,
	yTickFormatter,
	isLoading,
	isSmUp,
}: {
	data: T[];
	chartConfig: ChartConfig;
	chartKind: "area" | "line";
	series: MetricZoomSeriesDef[];
	yDomain?: readonly [number | "auto" | "dataMin", number | "auto" | "dataMax"];
	yTickFormatter?: (value: number) => string;
	isLoading: boolean;
	isSmUp: boolean;
}) {
	const seriesByKey = useMemo(() => {
		const map = new Map<string, MetricZoomSeriesDef>();
		for (const s of series) {
			map.set(s.dataKey, s);
		}
		return map;
	}, [series]);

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
				width={isSmUp ? 56 : 42}
				domain={yDomain as [number | "auto", number | "auto"]}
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
		</>
	);

	return (
		<ChartContainer
			config={chartConfig}
			className="aspect-auto h-[220px] w-full sm:h-[370px]"
		>
			{isLoading ? (
				<ChartSkeleton />
			) : chartKind === "area" ? (
				<AreaChart
					accessibilityLayer
					data={data}
					margin={{ top: 12, left: isSmUp ? 8 : 2, right: isSmUp ? 16 : 8, bottom: 4 }}
				>
					{chartBody}
				</AreaChart>
			) : (
				<LineChart
					accessibilityLayer
					data={data}
					margin={{ top: 12, left: isSmUp ? 8 : 2, right: isSmUp ? 16 : 8, bottom: 4 }}
				>
					{chartBody}
				</LineChart>
			)}
		</ChartContainer>
	);
}) as <T extends { timeStamp: string }>(props: {
	data: T[];
	chartConfig: ChartConfig;
	chartKind: "area" | "line";
	series: MetricZoomSeriesDef[];
	yDomain?: readonly [number | "auto" | "dataMin", number | "auto" | "dataMax"];
	yTickFormatter?: (value: number) => string;
	isLoading: boolean;
	isSmUp: boolean;
}) => React.JSX.Element;

/** 轻量级独立缩略时间轴滑块（纯 SVG 静态预览 + 60fps rAF 拖拽，完全不触碰 Recharts 内部重绘） */
function TimelineScrubber<T extends { timeStamp: string }>({
	data,
	series,
	startIndex,
	endIndex,
	onChangeRange,
}: {
	data: T[];
	series: MetricZoomSeriesDef[];
	startIndex: number;
	endIndex: number;
	onChangeRange: (
		range: { startIndex: number; endIndex: number } | null,
	) => void;
}) {
	const trackRef = useRef<HTMLDivElement | null>(null);
	const dragRef = useRef<{
		mode: "move" | "left" | "right";
		originClientX: number;
		originStart: number;
		originEnd: number;
		trackWidth: number;
	} | null>(null);
	const rafRef = useRef<number | null>(null);

	const maxIdx = Math.max(1, data.length - 1);
	const leftPct = (startIndex / maxIdx) * 100;
	const rightPct = (endIndex / maxIdx) * 100;
	const widthPct = Math.max(1.5, rightPct - leftPct);

	// 静态计算 120 点轻量 SVG 概览折线，拖动滑块时完全不重新计算
	const sparklinePath = useMemo(() => {
		if (data.length < 2 || series.length === 0) return "";
		const key = series[0].dataKey;
		const sampled = downsampleMinMax(data, 120, [key]);
		let min = Number.POSITIVE_INFINITY;
		let max = Number.NEGATIVE_INFINITY;
		const vals = sampled.map((d) => {
			const raw = (d as Record<string, unknown>)[key];
			const v = typeof raw === "number" && Number.isFinite(raw) ? raw : 0;
			if (v < min) min = v;
			if (v > max) max = v;
			return v;
		});
		const range = max - min || 1;
		const n = vals.length - 1;
		return vals
			.map((v, i) => {
				const x = ((i / n) * 100).toFixed(2);
				const y = (28 - ((v - min) / range) * 22).toFixed(2);
				return `${i === 0 ? "M" : "L"}${x},${y}`;
			})
			.join(" ");
	}, [data, series]);

	const startDrag = (
		e: ReactPointerEvent<HTMLDivElement>,
		mode: "move" | "left" | "right",
	) => {
		const track = trackRef.current;
		if (!track || data.length < 3) return;
		e.preventDefault();
		e.stopPropagation();
		track.setPointerCapture(e.pointerId);
		dragRef.current = {
			mode,
			originClientX: e.clientX,
			originStart: startIndex,
			originEnd: endIndex,
			trackWidth: Math.max(1, track.getBoundingClientRect().width),
		};
	};

	const handlePointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
		const drag = dragRef.current;
		if (!drag) return;
		const clientX = e.clientX;
		if (rafRef.current !== null) return;
		rafRef.current = window.requestAnimationFrame(() => {
			rafRef.current = null;
			const current = dragRef.current;
			if (!current) return;
			const deltaIdx = Math.round(
				((clientX - current.originClientX) / current.trackWidth) * maxIdx,
			);
			const minSpan = Math.min(3, maxIdx);
			let nextStart = current.originStart;
			let nextEnd = current.originEnd;

			if (current.mode === "move") {
				const span = current.originEnd - current.originStart;
				nextStart = Math.max(
					0,
					Math.min(maxIdx - span, current.originStart + deltaIdx),
				);
				nextEnd = nextStart + span;
			} else if (current.mode === "left") {
				nextStart = Math.max(
					0,
					Math.min(current.originEnd - minSpan, current.originStart + deltaIdx),
				);
			} else {
				nextEnd = Math.min(
					maxIdx,
					Math.max(current.originStart + minSpan, current.originEnd + deltaIdx),
				);
			}

			if (nextStart === 0 && nextEnd === maxIdx) {
				onChangeRange(null);
			} else {
				onChangeRange({ startIndex: nextStart, endIndex: nextEnd });
			}
		});
	};

	const stopDrag = (e: ReactPointerEvent<HTMLDivElement>) => {
		if (!dragRef.current) return;
		dragRef.current = null;
		if (rafRef.current !== null) {
			window.cancelAnimationFrame(rafRef.current);
			rafRef.current = null;
		}
		if (trackRef.current?.hasPointerCapture(e.pointerId)) {
			trackRef.current.releasePointerCapture(e.pointerId);
		}
	};

	if (data.length < 3) return null;

	return (
		<div className="space-y-1">
			<div
				ref={trackRef}
				data-testid="metric-zoom-scrubber"
				onPointerMove={handlePointerMove}
				onPointerUp={stopDrag}
				onPointerCancel={stopDrag}
				className="relative h-8 w-full touch-none select-none overflow-hidden rounded-lg border border-stone-200/80 bg-stone-100/70 dark:border-stone-800 dark:bg-stone-900/70"
			>
				{sparklinePath && (
					<svg
						viewBox="0 0 100 32"
						preserveAspectRatio="none"
						aria-hidden="true"
						className="pointer-events-none absolute inset-0 h-full w-full opacity-55"
					>
						<path
							d={sparklinePath}
							fill="none"
							stroke={series[0]?.color ?? "currentColor"}
							strokeWidth="1.2"
							vectorEffect="non-scaling-stroke"
						/>
					</svg>
				)}
				{/* 左侧未选中遮罩 */}
				<div
					className="pointer-events-none absolute inset-y-0 left-0 bg-stone-950/[0.06] dark:bg-black/35"
					style={{ width: `${leftPct}%` }}
				/>
				{/* 右侧未选中遮罩 */}
				<div
					className="pointer-events-none absolute inset-y-0 right-0 bg-stone-950/[0.06] dark:bg-black/35"
					style={{ width: `${Math.max(0, 100 - rightPct)}%` }}
				/>
				{/* 选中视野窗口（可拖动平移） */}
				<div
					onPointerDown={(e) => startDrag(e, "move")}
					className="absolute inset-y-0 cursor-grab border-x border-stone-500/80 bg-foreground/[0.06] active:cursor-grabbing dark:border-stone-400/70 dark:bg-white/[0.08]"
					style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
				>
					{/* 左侧缩放手柄（移动端加宽触控热区） */}
					<div
						onPointerDown={(e) => startDrag(e, "left")}
						className="absolute inset-y-0 -left-2.5 flex w-5 cursor-ew-resize items-center justify-center sm:-left-1.5 sm:w-3"
					>
						<span className="h-4 w-1 rounded-full bg-stone-500 sm:h-3.5 dark:bg-stone-300" />
					</div>
					{/* 右侧缩放手柄（移动端加宽触控热区） */}
					<div
						onPointerDown={(e) => startDrag(e, "right")}
						className="absolute inset-y-0 -right-2.5 flex w-5 cursor-ew-resize items-center justify-center sm:-right-1.5 sm:w-3"
					>
						<span className="h-4 w-1 rounded-full bg-stone-500 sm:h-3.5 dark:bg-stone-300" />
					</div>
				</div>
			</div>
			<div className="flex items-center justify-between text-[10px] text-muted-foreground tabular-nums">
				<span>{formatRelativeTime(Number(data[0].timeStamp))}</span>
				<span>
					{formatRelativeTime(
						Number(data[Math.floor(data.length / 2)].timeStamp),
					)}
				</span>
				<span>
					{formatRelativeTime(Number(data[data.length - 1].timeStamp))}
				</span>
			</div>
		</div>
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
	const isSmUp = useMediaQuery("(min-width: 640px)");
	const plotLeftPad = isSmUp ? 64 : 44;
	const [zoomRange, setZoomRange] = useState<{
		startIndex: number;
		endIndex: number;
	} | null>(null);
	const [autoScaleY, setAutoScaleY] = useState(false);

	// 切换时间周期或关闭弹窗时重置局部缩放
	const resetKey = `${period ?? ""}:${open}`;
	const [prevResetKey, setPrevResetKey] = useState(resetKey);
	if (prevResetKey !== resetKey) {
		setPrevResetKey(resetKey);
		setZoomRange(null);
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

	const dataKeys = useMemo(() => series.map((s) => s.dataKey), [series]);
	const renderData = useMemo(
		() => downsampleMinMax(visibleSlice, MAX_RENDER_POINTS, dataKeys),
		[visibleSlice, dataKeys],
	);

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

	const applyAnchoredZoom = useCallback(
		(factor: number, anchorRatio: number) => {
			if (data.length < 4) return;
			const maxIdx = data.length - 1;
			const minSpan = Math.min(4, maxIdx);
			setZoomRange((prev) => {
				const curStart = prev
					? Math.max(0, Math.min(prev.startIndex, maxIdx))
					: 0;
				const curEnd = prev
					? Math.max(curStart, Math.min(prev.endIndex, maxIdx))
					: maxIdx;
				const curSpan = Math.max(1, curEnd - curStart);

				let nextSpan = Math.round(curSpan * factor);
				if (factor < 1 && nextSpan >= curSpan) {
					nextSpan = curSpan - Math.max(2, Math.round(curSpan * 0.12));
				} else if (factor > 1 && nextSpan <= curSpan) {
					nextSpan = curSpan + Math.max(2, Math.round(curSpan * 0.15));
				}
				nextSpan = Math.max(minSpan, Math.min(maxIdx, nextSpan));

				if (nextSpan >= maxIdx) {
					return null;
				}
				const anchor = Math.max(0, Math.min(1, anchorRatio));
				const pivot = curStart + anchor * curSpan;
				const nextStart = Math.max(
					0,
					Math.min(maxIdx - nextSpan, Math.round(pivot - anchor * nextSpan)),
				);
				return { startIndex: nextStart, endIndex: nextStart + nextSpan };
			});
		},
		[data.length],
	);

	const applyPan = useCallback(
		(ratioDelta: number) => {
			if (data.length < 4) return;
			const maxIdx = data.length - 1;
			setZoomRange((prev) => {
				if (!prev) return prev;
				const curStart = Math.max(0, Math.min(prev.startIndex, maxIdx));
				const curEnd = Math.max(curStart, Math.min(prev.endIndex, maxIdx));
				const span = curEnd - curStart;
				if (span >= maxIdx) return null;
				const shift = Math.round(span * ratioDelta);
				if (shift === 0) return prev;
				const nextStart = Math.max(
					0,
					Math.min(maxIdx - span, curStart + shift),
				);
				return { startIndex: nextStart, endIndex: nextStart + span };
			});
		},
		[data.length],
	);

	const handleZoomStep = useCallback(
		(direction: "in" | "out") => {
			applyAnchoredZoom(direction === "in" ? 0.65 : 1.5, 0.5);
		},
		[applyAnchoredZoom],
	);

	// 非 passive 原生 wheel 监听：弹窗打开期间捕获 Ctrl+滚轮 / Cmd+滚轮 / 触控板双指捏合，
	// 彻底阻止浏览器缩放整个网页，改以鼠标光标位置为锚点平滑缩放曲线
	const chartBoxRef = useRef<HTMLDivElement | null>(null);
	const wheelPendingRef = useRef<{
		deltaY: number;
		anchor: number;
		rafId: number | null;
	}>({ deltaY: 0, anchor: 0.5, rafId: null });

	useEffect(() => {
		if (!open) return;
		const onWheel = (e: WheelEvent) => {
			const box = chartBoxRef.current;
			if (e.ctrlKey || e.metaKey) {
				e.preventDefault();
				e.stopPropagation();

				let anchor = 0.5;
				if (box) {
					const rect = box.getBoundingClientRect();
					const plotWidth = Math.max(
						1,
						rect.width - plotLeftPad - PLOT_RIGHT_PAD,
					);
					anchor = Math.max(
						0,
						Math.min(1, (e.clientX - rect.left - plotLeftPad) / plotWidth),
					);
				}

				const pending = wheelPendingRef.current;
				pending.deltaY += e.deltaY;
				pending.anchor = anchor;
				if (pending.rafId === null) {
					pending.rafId = window.requestAnimationFrame(() => {
						const dy = pending.deltaY;
						const a = pending.anchor;
						pending.deltaY = 0;
						pending.rafId = null;
						const clamped = Math.max(-220, Math.min(220, dy));
						const factor = Math.exp(clamped * 0.003);
						applyAnchoredZoom(factor, a);
					});
				}
				return;
			}

			// 已放大状态下，在曲线区域使用 Shift+滚轮 或 触控板横向滚动 可平滑左右平移
			if (box?.contains(e.target as Node)) {
				const panDelta = e.shiftKey
					? e.deltaY
					: Math.abs(e.deltaX) > Math.abs(e.deltaY)
						? e.deltaX
						: 0;
				if (Math.abs(panDelta) > 2) {
					e.preventDefault();
					applyPan(
						Math.sign(panDelta) * Math.min(0.25, Math.abs(panDelta) / 400),
					);
				}
			}
		};

		window.addEventListener("wheel", onWheel, { passive: false });
		return () => {
			window.removeEventListener("wheel", onWheel);
			if (wheelPendingRef.current.rafId !== null) {
				window.cancelAnimationFrame(wheelPendingRef.current.rafId);
				wheelPendingRef.current.rafId = null;
				wheelPendingRef.current.deltaY = 0;
			}
		};
	}, [open, plotLeftPad, applyAnchoredZoom, applyPan]);

	// 移动端双指捏合缩放曲线（阻止页面整体缩放，按双指中心时间点锚定）
	const pinchDistRef = useRef<number | null>(null);
	useEffect(() => {
		const box = chartBoxRef.current;
		if (!open || !box) return;

		const getTouchDist = (t1: Touch, t2: Touch) =>
			Math.hypot(t2.clientX - t1.clientX, t2.clientY - t1.clientY);

		const onTouchStart = (e: TouchEvent) => {
			if (e.touches.length === 2) {
				pinchDistRef.current = getTouchDist(e.touches[0], e.touches[1]);
			}
		};
		const onTouchMove = (e: TouchEvent) => {
			if (e.touches.length !== 2 || pinchDistRef.current === null) return;
			e.preventDefault();
			const dist = getTouchDist(e.touches[0], e.touches[1]);
			if (dist <= 0 || pinchDistRef.current <= 0) return;
			const ratio = pinchDistRef.current / dist;
			if (Math.abs(ratio - 1) < 0.04) return;
			const midX = (e.touches[0].clientX + e.touches[1].clientX) / 2;
			const rect = box.getBoundingClientRect();
			const plotWidth = Math.max(1, rect.width - plotLeftPad - PLOT_RIGHT_PAD);
			const anchor = Math.max(
				0,
				Math.min(1, (midX - rect.left - plotLeftPad) / plotWidth),
			);
			pinchDistRef.current = dist;
			applyAnchoredZoom(Math.max(0.65, Math.min(1.5, ratio)), anchor);
		};
		const onTouchEnd = (e: TouchEvent) => {
			if (e.touches.length < 2) {
				pinchDistRef.current = null;
			}
		};

		box.addEventListener("touchstart", onTouchStart, { passive: true });
		box.addEventListener("touchmove", onTouchMove, { passive: false });
		box.addEventListener("touchend", onTouchEnd, { passive: true });
		box.addEventListener("touchcancel", onTouchEnd, { passive: true });
		return () => {
			box.removeEventListener("touchstart", onTouchStart);
			box.removeEventListener("touchmove", onTouchMove);
			box.removeEventListener("touchend", onTouchEnd);
			box.removeEventListener("touchcancel", onTouchEnd);
		};
	}, [open, plotLeftPad, applyAnchoredZoom]);

	// 零 React 重渲染的原生 DOM 选区覆盖层：拖拽选框稳定 120fps，松手再一次性缩放
	const selectionBoxRef = useRef<HTMLDivElement | null>(null);
	const boxDragRef = useRef<{
		startX: number;
		curX: number;
		plotLeft: number;
		plotWidth: number;
		pointerId: number;
	} | null>(null);

	const handleChartPointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
		if (
			e.pointerType === "touch" ||
			e.button !== 0 ||
			isLoading ||
			data.length < 3 ||
			!safeRange
		)
			return;
		const box = chartBoxRef.current;
		if (!box) return;
		const rect = box.getBoundingClientRect();
		const plotLeft = plotLeftPad;
		const plotWidth = Math.max(1, rect.width - plotLeftPad - PLOT_RIGHT_PAD);
		const localX = Math.max(
			plotLeft,
			Math.min(plotLeft + plotWidth, e.clientX - rect.left),
		);
		boxDragRef.current = {
			startX: localX,
			curX: localX,
			plotLeft,
			plotWidth,
			pointerId: e.pointerId,
		};
		box.setPointerCapture(e.pointerId);
	};

	const handleChartPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
		const drag = boxDragRef.current;
		const box = chartBoxRef.current;
		const sel = selectionBoxRef.current;
		if (!drag || !box || !sel) return;
		const rect = box.getBoundingClientRect();
		const curX = Math.max(
			drag.plotLeft,
			Math.min(drag.plotLeft + drag.plotWidth, e.clientX - rect.left),
		);
		drag.curX = curX;
		const left = Math.min(drag.startX, curX);
		const width = Math.abs(curX - drag.startX);
		if (width >= 4) {
			sel.style.display = "block";
			sel.style.left = `${left}px`;
			sel.style.width = `${width}px`;
		} else {
			sel.style.display = "none";
		}
	};

	const finishChartDrag = (e: ReactPointerEvent<HTMLDivElement>) => {
		const drag = boxDragRef.current;
		const box = chartBoxRef.current;
		const sel = selectionBoxRef.current;
		if (!drag) return;
		boxDragRef.current = null;
		if (sel) {
			sel.style.display = "none";
		}
		if (box?.hasPointerCapture(e.pointerId)) {
			box.releasePointerCapture(e.pointerId);
		}
		const distance = Math.abs(drag.curX - drag.startX);
		if (distance < 8 || !safeRange) return;

		const leftRatio =
			(Math.min(drag.startX, drag.curX) - drag.plotLeft) / drag.plotWidth;
		const rightRatio =
			(Math.max(drag.startX, drag.curX) - drag.plotLeft) / drag.plotWidth;
		const span = safeRange.endIndex - safeRange.startIndex;
		const nextStart =
			safeRange.startIndex + Math.floor(Math.max(0, leftRatio) * span);
		const nextEnd =
			safeRange.startIndex + Math.ceil(Math.min(1, rightRatio) * span);
		if (nextEnd - nextStart >= 1) {
			setZoomRange({
				startIndex: Math.max(0, nextStart),
				endIndex: Math.min(data.length - 1, nextEnd),
			});
		}
	};

	const effectiveYDomain = useMemo(
		() => (canAutoScaleY && autoScaleY ? (["auto", "auto"] as const) : yDomain),
		[canAutoScaleY, autoScaleY, yDomain],
	);

	const visibleTimeRangeText = useMemo(() => {
		if (visibleSlice.length === 0) return "";
		const firstTs = Number(visibleSlice[0].timeStamp);
		const lastTs = Number(visibleSlice[visibleSlice.length - 1].timeStamp);
		if (!Number.isFinite(firstTs) || !Number.isFinite(lastTs)) return "";
		return `${formatTime(firstTs)} – ${formatTime(lastTs)} · ${visibleSlice.length} 个采样点`;
	}, [visibleSlice]);

	if (!open) return null;

	return (
		<Dialog open={open} onOpenChange={onOpenChange}>
			<DialogContent
				data-testid="metric-zoom-dialog"
				className="max-h-[92dvh] w-[calc(100vw-20px)] max-w-4xl gap-2.5 overflow-y-auto overscroll-contain rounded-2xl border-stone-200 p-3.5 sm:gap-3.5 sm:p-6 dark:border-stone-800"
			>
				<DialogHeader className="space-y-0.5 pr-7 text-left sm:space-y-1">
					<div className="flex flex-wrap items-baseline gap-2">
						<DialogTitle className="text-sm font-semibold sm:text-lg">
							{title}
						</DialogTitle>
						{subtitle && (
							<span className="text-[11px] text-muted-foreground tabular-nums sm:text-xs">
								{subtitle}
							</span>
						)}
					</div>
					<DialogDescription className="truncate text-[11px] text-muted-foreground tabular-nums sm:text-xs">
						{visibleTimeRangeText ||
							"按住 Ctrl + 滚轮（或双指捏合 / 鼠标框选）即可流畅缩放局部曲线"}
					</DialogDescription>
				</DialogHeader>

				{/* Controls: Mobile 2 clean rows (Period row + compact zoom toolbar); Desktop single row */}
				<div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
					{period && onPeriodChange ? (
						<div className="max-w-full [&>div]:mb-0 [&>div]:mt-0">
							<PeriodSelector
								selectedPeriod={period}
								onPeriodChange={onPeriodChange}
								isLogin={isLogin}
								isTsdbEnabled={isTsdbEnabled}
							/>
						</div>
					) : (
						<div className="hidden sm:block" />
					)}

					<div className="flex w-full items-center justify-between gap-1.5 sm:w-auto sm:justify-end">
						<div className="flex items-center gap-1.5">
							{canAutoScaleY && (
								<button
									type="button"
									aria-pressed={autoScaleY}
									onClick={() => setAutoScaleY((v) => !v)}
									className={cn(
										"inline-flex h-7 cursor-pointer items-center gap-1 rounded-full border px-2.5 text-[11px] font-medium transition-colors sm:text-xs",
										autoScaleY
											? "border-stone-400 bg-stone-100 text-foreground dark:border-stone-600 dark:bg-stone-800"
											: "border-stone-200 bg-card text-muted-foreground hover:text-foreground dark:border-stone-800",
									)}
								>
									Y 轴自适应
								</button>
							)}
						</div>

						<div className="flex items-center gap-1.5">
							{isZoomed && (
								<button
									type="button"
									data-testid="metric-zoom-reset"
									onClick={() => setZoomRange(null)}
									className="inline-flex h-7 cursor-pointer items-center gap-1 rounded-full border border-stone-300 bg-stone-100 px-2.5 text-[11px] font-medium text-foreground transition-colors hover:bg-stone-200/80 sm:text-xs dark:border-stone-700 dark:bg-stone-800 dark:hover:bg-stone-700"
								>
									<RotateCcw className="h-3 w-3" aria-hidden="true" />
									<span>重置</span>
									<span className="hidden sm:inline">缩放</span>
								</button>
							)}
							<div className="inline-flex items-center rounded-full border border-stone-200 bg-card p-0.5 dark:border-stone-800">
								<button
									type="button"
									onClick={() => handleZoomStep("out")}
									disabled={!isZoomed}
									title="缩小时间区间"
									aria-label="缩小时间区间"
									className="inline-flex h-6 cursor-pointer items-center gap-1 rounded-full px-2 text-xs font-medium text-foreground transition-colors hover:bg-stone-100 disabled:cursor-not-allowed disabled:opacity-35 sm:px-2.5 dark:hover:bg-stone-800"
								>
									<ZoomOut className="h-3.5 w-3.5" aria-hidden="true" />
									<span className="hidden sm:inline">缩小</span>
								</button>
								<span
									aria-hidden="true"
									className="h-3.5 w-px bg-stone-200 dark:bg-stone-800"
								/>
								<button
									type="button"
									onClick={() => handleZoomStep("in")}
									disabled={data.length < 4}
									title="放大时间区间"
									aria-label="放大时间区间"
									className="inline-flex h-6 cursor-pointer items-center gap-1 rounded-full px-2 text-xs font-medium text-foreground transition-colors hover:bg-stone-100 disabled:cursor-not-allowed disabled:opacity-35 sm:px-2.5 dark:hover:bg-stone-800"
								>
									<ZoomIn className="h-3.5 w-3.5" aria-hidden="true" />
									<span className="hidden sm:inline">放大</span>
								</button>
							</div>
						</div>
					</div>
				</div>

				{/* Current viewport summary strip: crisp 4-col grid on mobile, inline on desktop */}
				<div className="flex flex-col gap-2 rounded-xl border border-stone-200/80 bg-stone-50/60 px-3 py-2 text-xs tabular-nums sm:flex-row sm:flex-wrap sm:items-center sm:gap-x-5 sm:px-3.5 sm:py-2.5 dark:border-stone-800 dark:bg-stone-900/40">
					{seriesStats.map((stat) => (
						<div
							key={stat.dataKey}
							className="flex flex-col gap-1 sm:flex-row sm:flex-wrap sm:items-center sm:gap-3"
						>
							<span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-foreground sm:text-xs">
								<span
									className="size-2 rounded-full"
									style={{ backgroundColor: stat.color }}
								/>
								{stat.label}
							</span>
							<div className="grid grid-cols-4 gap-1.5 sm:contents">
								<div className="flex flex-col sm:flex-row sm:items-baseline sm:gap-1">
									<span className="text-[10px] text-muted-foreground sm:text-xs">
										当前
									</span>
									<strong className="font-semibold text-foreground">
										{stat.latest != null ? stat.formatValue(stat.latest) : "—"}
									</strong>
								</div>
								<div className="flex flex-col sm:flex-row sm:items-baseline sm:gap-1">
									<span className="text-[10px] text-muted-foreground sm:text-xs">
										最低
									</span>
									<strong className="font-semibold text-foreground">
										{stat.min != null ? stat.formatValue(stat.min) : "—"}
									</strong>
								</div>
								<div className="flex flex-col sm:flex-row sm:items-baseline sm:gap-1">
									<span className="text-[10px] text-muted-foreground sm:text-xs">
										平均
									</span>
									<strong className="font-semibold text-foreground">
										{stat.avg != null ? stat.formatValue(stat.avg) : "—"}
									</strong>
								</div>
								<div className="flex flex-col sm:flex-row sm:items-baseline sm:gap-1">
									<span className="text-[10px] text-muted-foreground sm:text-xs">
										最高
									</span>
									<strong className="font-semibold text-foreground">
										{stat.max != null ? stat.formatValue(stat.max) : "—"}
									</strong>
								</div>
							</div>
						</div>
					))}
				</div>

				{/* Enlarged Zoomable Chart with Zero-Rerender Drag Overlay + Ctrl+Wheel + Touch Pinch */}
				<div className="space-y-2 rounded-xl border border-stone-200/80 bg-card p-2 sm:space-y-2.5 sm:p-3 dark:border-stone-800">
					<div
						ref={chartBoxRef}
						data-testid="metric-zoom-canvas"
						className="relative select-none sm:cursor-crosshair"
						onPointerDown={handleChartPointerDown}
						onPointerMove={handleChartPointerMove}
						onPointerUp={finishChartDrag}
						onPointerCancel={finishChartDrag}
						onDoubleClick={() => {
							if (isZoomed) setZoomRange(null);
						}}
					>
						<MemoZoomPlot
							data={renderData}
							chartConfig={chartConfig}
							chartKind={chartKind}
							series={series}
							yDomain={effectiveYDomain}
							yTickFormatter={yTickFormatter}
							isLoading={isLoading}
							isSmUp={isSmUp}
						/>
						{/* 纯 DOM 选区遮罩，拖拽时完全不触发 React / Recharts 重绘 */}
						<div
							ref={selectionBoxRef}
							aria-hidden="true"
							style={{ display: "none" }}
							className="pointer-events-none absolute top-3 bottom-7 z-10 rounded-xs border border-stone-500/70 bg-stone-500/15 dark:border-stone-400/70 dark:bg-stone-300/15"
						/>
					</div>

					{!isLoading && safeRange && (
						<TimelineScrubber
							data={data}
							series={series}
							startIndex={safeRange.startIndex}
							endIndex={safeRange.endIndex}
							onChangeRange={setZoomRange}
						/>
					)}
				</div>

				<p className="hidden text-[11px] text-muted-foreground sm:block">
					操作：按住{" "}
					<kbd className="rounded border border-stone-300 px-1 py-0.5 font-mono text-[10px] dark:border-stone-700">
						Ctrl
					</kbd>{" "}
					+ 滚轮（或双指捏合）以鼠标位置为中心缩放；左键拖拽可框选放大；放大后可拖动下方滑块或{" "}
					<kbd className="rounded border border-stone-300 px-1 py-0.5 font-mono text-[10px] dark:border-stone-700">
						Shift
					</kbd>{" "}
					+ 滚轮平移；双击图表重置。
				</p>
				<p className="text-[11px] text-muted-foreground sm:hidden">
					提示：拖动下方滑块可缩放或左右平移，曲线区域支持双指捏合缩放，双击重置。
				</p>
			</DialogContent>
		</Dialog>
	);
}

import {
	ArrowDownIcon,
	ArrowsUpDownIcon,
	ArrowUpIcon,
	ChartBarSquareIcon,
	MapIcon,
	ViewColumnsIcon,
} from "@heroicons/react/20/solid";
import { Activity } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import GroupSwitch from "@/components/GroupSwitch";
import { SORT_TYPES, type SortContextType } from "@/context/sort-context";
import { TriNetworkPingSwitch } from "@/features/theme-custom/TriNetworkPing";
import { cn } from "@/lib/utils";
import type { useServerPreferences } from "./use-server-preferences";

type Props = ReturnType<typeof useServerPreferences> &
	SortContextType & {
		hasServers: boolean;
		hasServices: boolean;
		groupTabs: string[];
		customBackgroundImage: string | undefined;
	};

export function ServerControls({
	hasServers,
	hasServices,
	groupTabs,
	customBackgroundImage,
	showMap,
	showServices,
	inline,
	currentGroup,
	handleTagChange,
	toggleMap,
	toggleServices,
	toggleInline,
	sortType,
	sortOrder,
	setSortType,
	setSortOrder,
}: Props) {
	const { t } = useTranslation();

	return (
		<div hidden={!hasServers} className="mt-5 flex flex-col gap-2 sm:mt-6">
			<div className="flex flex-wrap items-center justify-between gap-2 server-overview-controls sm:flex-nowrap">
				<section className="flex items-center gap-1.5 sm:order-1 sm:shrink-0 sm:gap-2">
					<button
						type="button"
						onClick={toggleMap}
						className={cn(
							"inset-shadow-2xs inset-shadow-white/20 flex shrink-0 cursor-pointer flex-col items-center gap-0 rounded-[50px] bg-blue-100 p-2 text-blue-600 transition-all sm:p-2.5 dark:bg-blue-900 dark:text-blue-100",
							{
								"inset-shadow-black/20 bg-blue-600 text-white dark:bg-blue-100 dark:text-blue-600":
									showMap === "1",
							},
							{
								"bg-opacity-70 dark:bg-opacity-70": customBackgroundImage,
							},
						)}
					>
						<MapIcon className="size-[13px]" />
					</button>
					{hasServices && (
						<button
							type="button"
							onClick={toggleServices}
							className={cn(
								"inset-shadow-2xs inset-shadow-white/20 flex shrink-0 cursor-pointer flex-col items-center gap-0 rounded-[50px] bg-blue-100 p-2 text-blue-600 transition-all sm:p-2.5 dark:bg-blue-900 dark:text-blue-100",
								{
									"inset-shadow-black/20 bg-blue-600 text-white dark:bg-blue-100 dark:text-blue-600":
										showServices === "1",
								},
								{
									"bg-opacity-70 dark:bg-opacity-70": customBackgroundImage,
								},
							)}
						>
							<ChartBarSquareIcon className="size-[13px]" />
						</button>
					)}
					{hasServices && (
						<Link
							to="/latency"
							title={t("latencyMatrix.title", "全节点延迟与稳定性总览")}
							className={cn(
								"inset-shadow-2xs inset-shadow-white/20 inline-flex h-[30px] shrink-0 items-center gap-1 rounded-[50px] bg-emerald-100 px-2.5 text-xs font-semibold text-emerald-700 transition-all hover:bg-emerald-600 hover:text-white sm:h-8 dark:bg-emerald-950/80 dark:text-emerald-300 dark:hover:bg-emerald-500 dark:hover:text-white",
								{
									"bg-opacity-75 dark:bg-opacity-75": customBackgroundImage,
								},
							)}
						>
							<Activity className="size-3.5 shrink-0" aria-hidden="true" />
							<span className="hidden whitespace-nowrap sm:inline">
								{t("latencyMatrix.navLabel", "延迟对比")}
							</span>
						</Link>
					)}
					<button
						type="button"
						onClick={toggleInline}
						className={cn(
							"inset-shadow-2xs inset-shadow-white/20 hidden shrink-0 cursor-pointer flex-col items-center gap-0 rounded-[50px] bg-blue-100 p-2.5 text-blue-600 transition-all sm:flex dark:bg-blue-900 dark:text-blue-100",
							{
								"inset-shadow-black/20 bg-blue-600 text-white dark:bg-blue-100 dark:text-blue-600":
									inline === "1",
							},
							{
								"bg-opacity-70 dark:bg-opacity-70": customBackgroundImage,
							},
						)}
					>
						<ViewColumnsIcon className="size-[13px]" />
					</button>
				</section>
				{/* 单实例分组滑块：移动端 order-first 独占首行全宽，桌面端回到左侧按钮与排序条之间 */}
				<div
					className="order-first w-full empty:hidden sm:order-2 sm:w-auto sm:min-w-0 sm:flex-1"
					data-testid="group-switch-slot"
				>
					<GroupSwitch
						tabs={groupTabs}
						currentTab={currentGroup}
						setCurrentTab={handleTagChange}
					/>
				</div>
				<div className="flex shrink-0 items-center gap-2 sm:order-3">
					<TriNetworkPingSwitch
						className="hidden sm:inline-flex"
						customBackgroundImage={customBackgroundImage}
					/>
					<div
						className={cn(
							"flex h-8 items-center rounded-full border border-stone-200 bg-white text-xs text-stone-600 shadow-xs transition-all sm:text-sm dark:border-stone-800 dark:bg-stone-800 dark:text-stone-300 dark:shadow-none shrink-0",
							{
								"dark:border-stone-600/80 dark:bg-stone-800/80 bg-white/75":
									customBackgroundImage,
							},
							{
								" text-blue-600  dark:text-blue-400": sortType !== "default",
							},
						)}
					>
						<button
							type="button"
							aria-label="Toggle sort direction"
							onClick={() => setSortOrder(sortOrder === "asc" ? "desc" : "asc")}
							disabled={sortType === "default"}
							className="flex h-full cursor-pointer items-center gap-1 px-2.5 disabled:cursor-not-allowed disabled:opacity-40 sm:gap-1.5 sm:px-3"
						>
							<div className="text-stone-900 dark:text-stone-100">
								{sortOrder === "asc" && sortType !== "default" ? (
									<ArrowUpIcon className="size-3.5 shrink-0" />
								) : sortOrder === "desc" && sortType !== "default" ? (
									<ArrowDownIcon className="size-3.5 shrink-0" />
								) : (
									<ArrowsUpDownIcon className="size-3.5 shrink-0" />
								)}
							</div>

							<span className="font-medium text-stone-900 dark:text-stone-100">
								{t("sort.label")}
							</span>
						</button>
						<span className="text-stone-300 dark:text-stone-600 mb-0.5">|</span>
						<span className="relative ml-2 mr-2.5 inline-flex items-center sm:mr-3.25">
							<span
								className="pointer-events-none select-none opacity-0 text-xs font-medium whitespace-nowrap sm:text-sm"
								aria-hidden
							>
								{t(`sort.types.${sortType.replace(/ /g, "_")}`)}
							</span>
							<select
								aria-label="Sort metric"
								value={sortType}
								onChange={(e) => {
									const val = e.target.value as typeof sortType;
									setSortType(val);
									if (val === "default") setSortOrder("desc");
								}}
								className="absolute inset-0 cursor-pointer appearance-none bg-transparent text-xs font-medium outline-none sm:text-sm"
							>
								{SORT_TYPES.map((type) => (
									<option key={type} value={type}>
										{t(`sort.types.${type.replace(/ /g, "_")}`)}
									</option>
								))}
							</select>
						</span>
					</div>
				</div>
			</div>
			<div className="flex justify-end empty:hidden sm:hidden">
				<TriNetworkPingSwitch customBackgroundImage={customBackgroundImage} />
			</div>
		</div>
	);
}

import { useTranslation } from "react-i18next";
import { useActiveIndicator } from "@/hooks/use-active-indicator";
import { useRuntimeConfig } from "@/lib/runtime-config";
import { cn } from "@/lib/utils";

export default function TabSwitch({
	tabs,
	currentTab,
	setCurrentTab,
}: {
	tabs: string[];
	currentTab: string;
	setCurrentTab: (tab: string) => void;
}) {
	const { t } = useTranslation();
	const { containerRef, enableIndicatorAnimation, indicator, setItemRef } =
		useActiveIndicator(tabs, currentTab);
	const { backgroundImage: customBackgroundImage } = useRuntimeConfig();
	return (
		<div className="scrollbar-hidden z-30 flex max-w-full flex-col items-start overflow-x-auto rounded-[50px] touch-pan-x server-info-tab">
			<div
				ref={containerRef}
				className={cn(
					"relative flex w-max items-center gap-0.5 rounded-[50px] bg-stone-100 p-[3px] sm:gap-1 dark:bg-stone-800",
					{
						"bg-stone-100/70 dark:bg-stone-800/70": customBackgroundImage,
					},
				)}
			>
				{indicator && (
					<div
						className="active-indicator-fade-in absolute left-0 top-0 z-10 content-center bg-white shadow-lg shadow-black/5 dark:bg-stone-700 dark:shadow-white/5"
						style={{
							borderRadius: 46,
							height: indicator.height,
							transform: `translate(${indicator.x}px, ${indicator.y}px)`,
							transition: indicator.shouldAnimate
								? "transform 0.5s var(--timing), width 0.5s var(--timing), height 0.5s var(--timing)"
								: "none",
							width: indicator.width,
						}}
					/>
				)}
				{tabs.map((tab: string, index: number) => (
					<div
						key={tab}
						ref={setItemRef(index)}
						onClick={() => {
							if (currentTab !== tab) {
								enableIndicatorAnimation();
							}
							setCurrentTab(tab);
						}}
						className={cn(
							"relative cursor-pointer rounded-3xl px-2.5 py-1.5 text-xs font-semibold transition-all duration-500 ease-in-out hover:text-stone-950 sm:px-3 sm:py-2 sm:text-[13px] hover:dark:text-stone-50",
							currentTab === tab
								? "text-black dark:text-white"
								: "text-stone-400 dark:text-stone-500",
						)}
					>
						<div className="relative z-20 flex items-center gap-1">
							<p className="whitespace-nowrap">
								{t(`tabSwitch.${tab}`, {
									defaultValue: tab === "Unlock" ? "流媒体 & 体检" : tab,
								})}
							</p>
						</div>
					</div>
				))}
			</div>
		</div>
	);
}

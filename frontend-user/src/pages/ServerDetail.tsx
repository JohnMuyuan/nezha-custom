import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Navigate, useParams } from "react-router-dom";
import OnlineHistorySkeleton from "@/components/loading/OnlineHistorySkeleton";
import { ServerDetailChartLoading } from "@/components/loading/ServerDetailLoading";
import NetworkChartLoading from "@/components/NetworkChartLoading";
import RetryableLazy from "@/components/RetryableLazy";
import ServerDetailOverview from "@/components/ServerDetailOverview";
import TabSwitch from "@/components/TabSwitch";
import { Separator } from "@/components/ui/separator";
import { useThemeConfig } from "@/features/theme-custom/theme-config";
import { useWebSocketContext } from "@/hooks/use-websocket-context";
import {
	getPreloadedServerDetailChart,
	loadServerDetailChart,
} from "@/lib/server-detail-preload";

const loadNetworkChart = () =>
	import("@/components/NetworkChart").then((module) => ({
		default: module.NetworkChart,
	}));

const loadOnlineHistory = () =>
	import("@/components/ServerDetailOnlineHistory").then((module) => ({
		default: module.default,
	}));

const loadServerInspectionTab = () =>
	import("@/features/theme-custom/ServerInspectionTab").then((module) => ({
		default: module.default,
	}));

export default function ServerDetail() {
	const { t } = useTranslation();
	const { media_unlock } = useThemeConfig();
	const { lastData } = useWebSocketContext();

	useEffect(() => {
		window.scrollTo({ top: 0, left: 0, behavior: "instant" });
	}, []);

	const { id: server_id } = useParams();
	const numericServerId = Number(server_id);
	const activeServer = lastData?.servers?.find((s) => s.id === numericServerId);
	const isMainlandChina =
		activeServer?.country_code?.trim().toUpperCase() === "CN";
	const showUnlockTab =
		media_unlock.enabled &&
		!(media_unlock.skip_china_mainland && isMainlandChina);

	const tabs = useMemo(
		() =>
			showUnlockTab
				? ["Detail", "Network", "Online", "Unlock"]
				: ["Detail", "Network", "Online"],
		[showUnlockTab],
	);
	const [currentTab, setCurrentTab] = useState("Detail");

	useEffect(() => {
		if (!showUnlockTab && currentTab === "Unlock") {
			setCurrentTab("Detail");
		}
	}, [showUnlockTab, currentTab]);

	if (!server_id) {
		return <Navigate to="/404" replace />;
	}

	return (
		<div className="mx-auto w-full max-w-5xl px-0 flex flex-col gap-4 server-info">
			<ServerDetailOverview server_id={server_id} />
			<section className="my-2 flex w-full items-center justify-center gap-2">
				<Separator className="hidden flex-1 sm:block" />
				<div className="flex max-w-full items-center justify-center">
					<TabSwitch
						tabs={tabs}
						currentTab={currentTab}
						setCurrentTab={setCurrentTab}
					/>
				</div>
				<Separator className="hidden flex-1 sm:block" />
			</section>

			{currentTab === "Detail" && (
				<RetryableLazy
					load={loadServerDetailChart}
					getPreloaded={getPreloadedServerDetailChart}
					componentProps={{ server_id }}
					fallback={<ServerDetailChartLoading />}
					resetKey={server_id}
					title={t("error.chartFailed")}
				/>
			)}
			{currentTab === "Network" && (
				<RetryableLazy
					load={loadNetworkChart}
					componentProps={{ server_id: numericServerId, show: true }}
					fallback={<NetworkChartLoading />}
					resetKey={server_id}
					title={t("error.chartFailed")}
				/>
			)}
			{currentTab === "Online" && (
				<RetryableLazy
					load={loadOnlineHistory}
					componentProps={{ server_id }}
					fallback={<OnlineHistorySkeleton />}
					resetKey={server_id}
					title={t("error.chartFailed")}
				/>
			)}
			{currentTab === "Unlock" && showUnlockTab && (
				<RetryableLazy
					load={loadServerInspectionTab}
					componentProps={{ server_id: numericServerId }}
					fallback={<OnlineHistorySkeleton />}
					resetKey={server_id}
					title={t("error.chartFailed")}
				/>
			)}
		</div>
	);
}

// Add-on overlay: replaces the OSS "contact us" settings page with the add-on cluster's settings.
// They come from environment variables, so the page is read-only.
import { Card, CardContent } from "@/components/ui/card";
import { getLocale } from "@/lib/i18n";
import { getErrorMessage } from "@/lib/store";
import { useGetClusterSettingsQuery } from "@/lib/store/apis/addonClusterApi";
import { Trans, useTranslation } from "react-i18next";
import ClusterDisabledNotice from "./clusterDisabledNotice";

export default function ClusterSettingsView() {
	const { t } = useTranslation("config");
	const { data, isLoading, error } = useGetClusterSettingsQuery();
	const sec = (v?: number) => (v === undefined ? "-" : `${new Intl.NumberFormat(getLocale()).format(v)} s`); // i18n-ignore: unit
	const rows: { label: string; env?: string; value: string }[] = data?.enabled
		? [
				{ label: t("addonCluster.settings.redis"), env: "BIFROST_CLUSTER_REDIS_URL", value: data.redis ?? "-" },
				{ label: t("addonCluster.settings.prefix"), env: "BIFROST_CLUSTER_CHANNEL_PREFIX", value: data.channel_prefix ?? "-" },
				{ label: t("addonCluster.settings.reconcile"), env: "BIFROST_CLUSTER_RECONCILE_INTERVAL", value: sec(data.reconcile_interval_s) },
				{ label: t("addonCluster.settings.usage"), env: "BIFROST_CLUSTER_USAGE_INTERVAL", value: sec(data.usage_interval_s) },
				{ label: t("addonCluster.settings.heartbeat"), value: t("addonCluster.settings.everyFor", { every: sec(data.heartbeat_interval_s), ttl: sec(data.heartbeat_ttl_s) }) },
				{ label: t("addonCluster.settings.memory"), value: sec(data.memory_interval_s) },
				{
					label: t("addonCluster.settings.leader"),
					value: data.leader_election
						? t("addonCluster.settings.everyFor", { every: sec(data.leader_renew_s), ttl: sec(data.leader_ttl_s) })
						: t("addonCluster.settings.leaderOff"),
				},
			]
		: [];

	return (
		<div className="mx-auto w-full max-w-4xl space-y-4" data-testid="cluster-settings-view">
			<div>
				<h2 className="text-lg font-semibold">{t("addonCluster.settingsTitle")}</h2>
				<p className="text-muted-foreground text-sm">
					<Trans t={t} i18nKey="addonCluster.settingsDescription" components={{ code0: <code className="font-mono" /> }} />
				</p>
			</div>
			{isLoading ? (
				<p className="text-muted-foreground text-sm">{t("addonCluster.loading")}</p>
			) : error ? (
				<p className="text-destructive text-sm" data-testid="cluster-settings-error">
					{getErrorMessage(error)}
				</p>
			) : !data?.enabled ? (
				<ClusterDisabledNotice />
			) : (
				<Card>
					<CardContent className="divide-y p-0">
						{rows.map((r) => (
							<div key={r.label} className="flex items-center justify-between gap-4 px-4 py-3 text-sm">
								<div>
									<div className="font-medium">{r.label}</div>
									{r.env && <code className="text-muted-foreground font-mono text-xs">{r.env}</code>}
								</div>
								<span className="font-mono break-all">{r.value}</span>
							</div>
						))}
					</CardContent>
				</Card>
			)}
		</div>
	);
}

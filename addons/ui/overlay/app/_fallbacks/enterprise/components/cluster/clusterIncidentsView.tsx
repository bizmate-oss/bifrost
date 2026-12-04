// Add-on overlay: replaces the OSS "contact us" incidents page with the add-on cluster's incidents.
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { getErrorMessage } from "@/lib/store";
import { ClusterIncident, useGetClusterIncidentsQuery } from "@/lib/store/apis/addonClusterApi";
import { formatBytes } from "@/lib/utils/strings";
import { formatDistanceStrict } from "date-fns";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import ClusterDisabledNotice from "./clusterDisabledNotice";

const POLL_MS = 10000;
const STATUS_FILTERS = ["all", "open", "resolved"] as const;
const CATEGORY_FILTERS = ["all", "memory", "delivery", "database", "cluster"] as const;

const severityVariant = { info: "secondary", warning: "outline", critical: "destructive" } as const;

function IncidentTitle({ inc }: { inc: ClusterIncident }) {
	const { t } = useTranslation("config");
	const p = inc.params ?? {};
	switch (inc.code) {
		case "store_unreachable":
			return <>{t("addonCluster.incidentCodes.store_unreachable", { store: t(`addonCluster.stores.${p.store === "logs_store" ? "logs_store" : "config_store"}`) })}</>;
		case "memory_high":
			return <>{t("addonCluster.incidentCodes.memory_high", { used: formatBytes(Number(p.used)), limit: formatBytes(Number(p.limit)) })}</>;
		case "node_lost":
			return <>{t("addonCluster.incidentCodes.node_lost", { node: p.hostname || (p.node ?? "").slice(0, 8) })}</>;
		default:
			return <>{t(`addonCluster.incidentCodes.${inc.code}`)}</>;
	}
}

export default function ClusterIncidentsView() {
	const { t } = useTranslation("config");
	const { data, isLoading, error } = useGetClusterIncidentsQuery(undefined, { pollingInterval: POLL_MS });
	const [status, setStatus] = useState<(typeof STATUS_FILTERS)[number]>("all");
	const [category, setCategory] = useState<(typeof CATEGORY_FILTERS)[number]>("all");
	const locale = dateFnsLocale(getLocale());
	const all = data?.incidents ?? [];
	const openCount = all.filter((i) => !i.resolved_at).length;
	const shown = all.filter(
		(i) => (status === "all" || (status === "open") === !i.resolved_at) && (category === "all" || i.category === category),
	);

	return (
		<div className="mx-auto w-full max-w-7xl space-y-4" data-testid="cluster-incidents-view">
			<div>
				<h2 className="text-lg font-semibold">{t("addonCluster.incidentsTitle")}</h2>
				<p className="text-muted-foreground text-sm">{t("addonCluster.incidentsDescription")}</p>
			</div>
			{isLoading ? (
				<p className="text-muted-foreground text-sm">{t("addonCluster.loading")}</p>
			) : error ? (
				<p className="text-destructive text-sm" data-testid="cluster-incidents-error">
					{getErrorMessage(error)}
				</p>
			) : !data?.enabled ? (
				<ClusterDisabledNotice />
			) : (
				<>
					<div className="flex flex-wrap items-center gap-2">
						{STATUS_FILTERS.map((f) => (
							<Button key={f} size="sm" variant={status === f ? "default" : "outline"} onClick={() => setStatus(f)} data-testid={`cluster-incidents-status-${f}`}>
								{t(`addonCluster.statusFilter.${f}`)}
								{f === "open" && openCount > 0 && <Badge variant="destructive">{openCount}</Badge>}
							</Button>
						))}
						<span className="bg-border mx-1 h-5 w-px" />
						{CATEGORY_FILTERS.map((f) => (
							<Button key={f} size="sm" variant={category === f ? "default" : "outline"} onClick={() => setCategory(f)} data-testid={`cluster-incidents-category-${f}`}>
								{f === "all" ? t("addonCluster.categoryAll") : t(`addonCluster.categories.${f}`)}
							</Button>
						))}
					</div>
					{shown.length === 0 ? (
						<p className="text-muted-foreground text-sm" data-testid="cluster-incidents-empty">
							{t("addonCluster.noIncidents")}
						</p>
					) : (
						<Table data-testid="cluster-incidents-table">
							<TableHeader>
								<TableRow>
									<TableHead>{t("addonCluster.status")}</TableHead>
									<TableHead>{t("addonCluster.incident")}</TableHead>
									<TableHead>{t("addonCluster.category")}</TableHead>
									<TableHead>{t("addonCluster.node")}</TableHead>
									<TableHead>{t("addonCluster.startedAt")}</TableHead>
									<TableHead>{t("addonCluster.duration")}</TableHead>
									<TableHead className="text-right">{t("addonCluster.occurrences")}</TableHead>
								</TableRow>
							</TableHeader>
							<TableBody>
								{shown.map((inc) => (
									<TableRow key={inc.id} data-testid={`cluster-incident-row-${inc.id}`}>
										<TableCell>
											{inc.resolved_at ? (
												<Badge variant="secondary">{t("addonCluster.resolved")}</Badge>
											) : inc.orphaned ? (
												<Badge variant="outline" title={t("addonCluster.nodeGoneHint")}>
													{t("addonCluster.nodeGone")}
												</Badge>
											) : (
												<Badge variant="destructive">{t("addonCluster.open")}</Badge>
											)}
										</TableCell>
										<TableCell>
											<div className="flex items-center gap-2">
												<Badge variant={severityVariant[inc.severity]}>{t(`addonCluster.severities.${inc.severity}`)}</Badge>
												<span className="font-medium">
													<IncidentTitle inc={inc} />
												</span>
											</div>
											{inc.message && (
												<code className="text-muted-foreground block max-w-[40rem] truncate font-mono text-xs" title={inc.message}>
													{inc.message}
												</code>
											)}
										</TableCell>
										<TableCell>{t(`addonCluster.categories.${inc.category}`)}</TableCell>
										<TableCell>
											<span>{inc.hostname}</span>
											{inc.node === data.self && (
												<Badge variant="secondary" className="ml-1">
													{t("addonCluster.thisNode")}
												</Badge>
											)}
											<div className="text-muted-foreground font-mono text-xs">{inc.node.slice(0, 8)}</div>
										</TableCell>
										<TableCell className="whitespace-nowrap">{new Date(inc.started_at).toLocaleString(getLocale())}</TableCell>
										<TableCell className="whitespace-nowrap">
											{formatDistanceStrict(new Date(inc.resolved_at ?? inc.last_seen), new Date(inc.started_at), { locale })}
										</TableCell>
										<TableCell className="text-right">{inc.count}</TableCell>
									</TableRow>
								))}
							</TableBody>
						</Table>
					)}
				</>
			)}
		</div>
	);
}

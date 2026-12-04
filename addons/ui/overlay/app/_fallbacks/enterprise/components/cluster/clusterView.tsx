// Add-on overlay: replaces the OSS "contact us" cluster page with the nodes of the add-on cluster.
import { Badge } from "@/components/ui/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { getErrorMessage } from "@/lib/store";
import { useGetClusterNodesQuery } from "@/lib/store/apis/addonClusterApi";
import { formatBytes } from "@/lib/utils/strings";
import { useTranslation } from "react-i18next";
import ClusterDisabledNotice from "./clusterDisabledNotice";

const POLL_MS = 5000;

export default function ClusterPage() {
	const { t } = useTranslation("config");
	const { data, isLoading, error } = useGetClusterNodesQuery(undefined, { pollingInterval: POLL_MS });
	const num = new Intl.NumberFormat(getLocale(), { maximumFractionDigits: 1 });
	const nodes = [...(data?.nodes ?? [])].sort((a, b) => a.hostname.localeCompare(b.hostname));

	return (
		<div className="space-y-4" data-testid="cluster-nodes-view">
			<div>
				<h2 className="text-lg font-semibold">{t("addonCluster.nodesTitle")}</h2>
				<p className="text-muted-foreground text-sm">{t("addonCluster.nodesDescription")}</p>
			</div>
			{isLoading ? (
				<p className="text-muted-foreground text-sm">{t("addonCluster.loading")}</p>
			) : error ? (
				<p className="text-destructive text-sm" data-testid="cluster-nodes-error">
					{getErrorMessage(error)}
				</p>
			) : !data?.enabled ? (
				<ClusterDisabledNotice />
			) : (
				<Table data-testid="cluster-nodes-table">
					<TableHeader>
						<TableRow>
							<TableHead>{t("addonCluster.node")}</TableHead>
							<TableHead>{t("addonCluster.version")}</TableHead>
							<TableHead>{t("addonCluster.cpu")}</TableHead>
							<TableHead>{t("addonCluster.heap")}</TableHead>
							<TableHead>{t("addonCluster.reserved")}</TableHead>
							<TableHead>{t("addonCluster.goroutines")}</TableHead>
							<TableHead>{t("addonCluster.requestRate")}</TableHead>
							<TableHead>{t("addonCluster.startedAt")}</TableHead>
							<TableHead>{t("addonCluster.lastSeen")}</TableHead>
						</TableRow>
					</TableHeader>
					<TableBody>
						{nodes.map((n) => (
							<TableRow key={n.id} data-testid={`cluster-node-row-${n.id}`}>
								<TableCell>
									<div className="flex flex-wrap items-center gap-1">
										<span className="font-medium">{n.hostname}</span>
										{n.id === data.self && <Badge variant="secondary">{t("addonCluster.thisNode")}</Badge>}
										{n.leader && <Badge>{t("addonCluster.leader")}</Badge>}
									</div>
									<div className="text-muted-foreground font-mono text-xs">{n.id}</div>
								</TableCell>
								<TableCell className="text-xs">{n.version}</TableCell>
								<TableCell>
									{num.format(n.cpu_percent)}% <span className="text-muted-foreground text-xs">× {n.num_cpu}</span>
								</TableCell>
								<TableCell>{formatBytes(n.heap_bytes)}</TableCell>
								<TableCell>{formatBytes(n.sys_bytes)}</TableCell>
								<TableCell>{num.format(n.goroutines)}</TableCell>
								<TableCell>{num.format(n.requests_per_sec)}</TableCell>
								<TableCell>{new Date(n.started_at).toLocaleString(getLocale())}</TableCell>
								<TableCell>{new Date(n.last_seen).toLocaleTimeString(getLocale())}</TableCell>
							</TableRow>
						))}
					</TableBody>
				</Table>
			)}
		</div>
	);
}

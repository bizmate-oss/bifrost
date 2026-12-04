// Add-on overlay: replaces the OSS "contact us" in-memory page with each node's live-store snapshot.
import { Badge } from "@/components/ui/badge";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { getErrorMessage } from "@/lib/store";
import { useGetClusterMemoryQuery } from "@/lib/store/apis/addonClusterApi";
import { formatBytes } from "@/lib/utils/strings";
import { useState } from "react";
import { useTranslation } from "react-i18next";

const POLL_MS = 30000;

export default function ClusterMemoryView() {
	const { t } = useTranslation("config");
	const { data, isLoading, error } = useGetClusterMemoryQuery(undefined, { pollingInterval: POLL_MS });
	const [picked, setPicked] = useState("");
	const num = new Intl.NumberFormat(getLocale());
	const node = data?.nodes.find((n) => n.node === (picked || data.self)) ?? data?.nodes[0];
	const structures = [...(node?.structures ?? [])].sort((a, b) => b.bytes - a.bytes || b.entries - a.entries);
	const totalBytes = structures.reduce((sum, s) => sum + s.bytes, 0);
	const totalEntries = structures.reduce((sum, s) => sum + s.entries, 0);

	return (
		<div className="mx-auto max-w-7xl space-y-4" data-testid="cluster-memory-view">
			<div>
				<h2 className="text-lg font-semibold">{t("addonCluster.memoryTitle")}</h2>
				<p className="text-muted-foreground text-sm">{t("addonCluster.memoryDescription")}</p>
			</div>
			{isLoading ? (
				<p className="text-muted-foreground text-sm">{t("addonCluster.loading")}</p>
			) : error ? (
				<p className="text-destructive text-sm" data-testid="cluster-memory-error">
					{getErrorMessage(error)}
				</p>
			) : (
				<>
					{data?.error && <p className="text-destructive text-sm">{data.error}</p>}
					<div className="flex flex-wrap items-center gap-4">
						{data?.enabled && (
							<Select value={node?.node ?? ""} onValueChange={setPicked}>
								<SelectTrigger className="w-80" data-testid="cluster-memory-node-select">
									<SelectValue />
								</SelectTrigger>
								<SelectContent>
									{data.nodes.map((n) => (
										<SelectItem key={n.node} value={n.node}>
											{n.node === data.self ? t("addonCluster.nodeOptionSelf", { host: n.hostname }) : n.hostname}{" "}
											<span className="text-muted-foreground font-mono text-xs">{n.node.slice(0, 8)}</span>
										</SelectItem>
									))}
								</SelectContent>
							</Select>
						)}
						<span className="text-sm" data-testid="cluster-memory-totals">
							{t("addonCluster.memoryTotals", { entries: num.format(totalEntries), size: formatBytes(totalBytes) })}
						</span>
						{node && (
							<span className="text-muted-foreground text-sm">
								{t("addonCluster.takenAt", { time: new Date(node.taken_at).toLocaleTimeString(getLocale()) })}
							</span>
						)}
					</div>
					<Table data-testid="cluster-memory-table">
						<TableHeader>
							<TableRow>
								<TableHead>{t("addonCluster.structure")}</TableHead>
								<TableHead>{t("addonCluster.kind")}</TableHead>
								<TableHead className="text-right">{t("addonCluster.entries")}</TableHead>
								<TableHead className="text-right">{t("addonCluster.estimatedSize")}</TableHead>
							</TableRow>
						</TableHeader>
						<TableBody>
							{structures.map((s) => (
								<TableRow key={`${s.kind}:${s.name}`}>
									<TableCell className="font-mono text-xs">{s.name}</TableCell>
									<TableCell>
										<Badge variant="secondary">{t(`addonCluster.kinds.${s.kind}`)}</Badge>
									</TableCell>
									<TableCell className="text-right">{num.format(s.entries)}</TableCell>
									<TableCell className="text-right">{s.size_estimated ? formatBytes(s.bytes) : t("addonCluster.notSized")}</TableCell>
								</TableRow>
							))}
						</TableBody>
					</Table>
				</>
			)}
		</div>
	);
}

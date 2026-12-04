// Add-on overlay: replaces the OSS "contact us" storage page with the stores the add-on cluster shares.
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { getErrorMessage } from "@/lib/store";
import { ClusterStore, useGetClusterStorageQuery } from "@/lib/store/apis/addonClusterApi";
import { formatBytes } from "@/lib/utils/strings";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import ClusterDisabledNotice from "./clusterDisabledNotice";

const POLL_MS = 10000;

function Row({ label, value }: { label: string; value: ReactNode }) {
	return (
		<div className="flex justify-between gap-4 text-sm">
			<span className="text-muted-foreground">{label}</span>
			<span className="text-right font-mono break-all">{value}</span>
		</div>
	);
}

function StoreCard({ store }: { store: ClusterStore }) {
	const { t } = useTranslation("config");
	const num = new Intl.NumberFormat(getLocale(), { maximumFractionDigits: 2 });
	return (
		<Card data-testid={`cluster-store-${store.kind}`}>
			<CardHeader>
				<CardTitle className="flex items-center justify-between gap-2 text-base">
					<span>{t(`addonCluster.stores.${store.kind}`)}</span>
					<Badge variant={store.reachable ? "secondary" : "destructive"}>
						{store.reachable ? t("addonCluster.reachable") : t("addonCluster.unreachable")}
					</Badge>
				</CardTitle>
			</CardHeader>
			<CardContent className="space-y-1">
				<Row label={t("addonCluster.type")} value={store.type || "-"} />
				{store.error && <p className="text-destructive text-sm break-all">{store.error}</p>}
				{store.reachable && <Row label={t("addonCluster.latency")} value={`${num.format(store.latency_ms)} ms` /* i18n-ignore: unit */} />}
				{store.version && <Row label={t("addonCluster.version")} value={store.version} />}
				{!!store.size_bytes && <Row label={t("addonCluster.size")} value={formatBytes(store.size_bytes)} />}
				{store.pool && (
					<>
						<Row label={t("addonCluster.poolOpen")} value={`${store.pool.open} / ${store.pool.max_open || "∞"}`} />
						<Row label={t("addonCluster.poolInUse")} value={store.pool.in_use} />
						<Row label={t("addonCluster.poolIdle")} value={store.pool.idle} />
						<Row label={t("addonCluster.poolWaits")} value={`${store.pool.wait_count} (${num.format(store.pool.wait_ms)} ms)` /* i18n-ignore: numbers */} />
					</>
				)}
				{Object.entries(store.details ?? {}).map(([k, v]) => (
					<Row key={k} label={k} value={String(v)} />
				))}
			</CardContent>
		</Card>
	);
}

function QueryText({ query }: { query: string }) {
	return <code className="block max-w-[48rem] truncate font-mono text-xs" title={query}>{query}</code>;
}

// SlowQueries lists a Postgres store's long-running statements and, with pg_stat_statements, its
// slowest statements on average.
function SlowQueries({ store }: { store: ClusterStore }) {
	const { t } = useTranslation("config");
	const num = new Intl.NumberFormat(getLocale(), { maximumFractionDigits: 1 });
	const active = store.active_queries ?? [];
	const top = store.top_statements ?? [];
	return (
		<Card data-testid={`cluster-slow-queries-${store.kind}`}>
			<CardHeader>
				<CardTitle className="text-base">{t("addonCluster.slowQueriesTitle", { store: t(`addonCluster.stores.${store.kind}`) })}</CardTitle>
			</CardHeader>
			<CardContent className="space-y-4">
				<div className="space-y-2">
					<h3 className="text-sm font-medium">{t("addonCluster.activeQueries")}</h3>
					{active.length === 0 ? (
						<p className="text-muted-foreground text-sm">{t("addonCluster.noActiveQueries")}</p>
					) : (
						<Table>
							<TableHeader>
								<TableRow>
									<TableHead>{t("addonCluster.duration")}</TableHead>
									<TableHead>{t("addonCluster.state")}</TableHead>
									<TableHead>{t("addonCluster.query")}</TableHead>
								</TableRow>
							</TableHeader>
							<TableBody>
								{active.map((q) => (
									<TableRow key={q.pid}>
										<TableCell className="whitespace-nowrap">{`${num.format(q.duration_ms)} ms` /* i18n-ignore: unit */}</TableCell>
										<TableCell className="text-xs">{q.wait_event ? `${q.state} · ${q.wait_event}` : q.state}</TableCell>
										<TableCell>
											<QueryText query={q.query} />
										</TableCell>
									</TableRow>
								))}
							</TableBody>
						</Table>
					)}
				</div>
				<div className="space-y-2">
					<h3 className="text-sm font-medium">{t("addonCluster.topStatements")}</h3>
					{store.statements_error ? (
						<p className="text-muted-foreground text-sm break-all" data-testid={`cluster-statements-hint-${store.kind}`}>
							{store.statements_error}
						</p>
					) : top.length === 0 ? (
						<p className="text-muted-foreground text-sm">{t("addonCluster.noStatements")}</p>
					) : (
						<Table>
							<TableHeader>
								<TableRow>
									<TableHead>{t("addonCluster.meanTime")}</TableHead>
									<TableHead>{t("addonCluster.maxTime")}</TableHead>
									<TableHead>{t("addonCluster.calls")}</TableHead>
									<TableHead>{t("addonCluster.totalTime")}</TableHead>
									<TableHead>{t("addonCluster.query")}</TableHead>
								</TableRow>
							</TableHeader>
							<TableBody>
								{top.map((q) => (
									<TableRow key={q.query}>
										<TableCell className="whitespace-nowrap">{`${num.format(q.mean_ms)} ms` /* i18n-ignore: unit */}</TableCell>
										<TableCell className="whitespace-nowrap">{`${num.format(q.max_ms)} ms` /* i18n-ignore: unit */}</TableCell>
										<TableCell>{num.format(q.calls)}</TableCell>
										<TableCell className="whitespace-nowrap">{`${num.format(q.total_ms)} ms` /* i18n-ignore: unit */}</TableCell>
										<TableCell>
											<QueryText query={q.query} />
										</TableCell>
									</TableRow>
								))}
							</TableBody>
						</Table>
					)}
				</div>
			</CardContent>
		</Card>
	);
}

export default function ClusterStorageView() {
	const { t } = useTranslation("config");
	const { data, isLoading, error } = useGetClusterStorageQuery(undefined, { pollingInterval: POLL_MS });

	return (
		<div className="space-y-4" data-testid="cluster-storage-view">
			<div>
				<h2 className="text-lg font-semibold">{t("addonCluster.storageTitle")}</h2>
				<p className="text-muted-foreground text-sm">{t("addonCluster.storageDescription")}</p>
			</div>
			{isLoading ? (
				<p className="text-muted-foreground text-sm">{t("addonCluster.loading")}</p>
			) : error ? (
				<p className="text-destructive text-sm" data-testid="cluster-storage-error">
					{getErrorMessage(error)}
				</p>
			) : (
				<>
					{!data?.enabled && <ClusterDisabledNotice />}
					<div className="grid gap-4 md:grid-cols-3">
						{data?.stores?.map((s) => (
							<StoreCard key={s.kind} store={s} />
						))}
					</div>
					{data?.stores
						?.filter((s) => s.reachable && s.type === "postgres")
						.map((s) => (
							<SlowQueries key={s.kind} store={s} />
						))}
				</>
			)}
		</div>
	);
}

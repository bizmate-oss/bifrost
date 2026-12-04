// Add-on: cluster status served by addons/cluster. Without BIFROST_CLUSTER_REDIS_URL, nodes and
// settings answer { enabled: false }; storage and memory describe the local node.
import { baseApi } from "./baseApi";

export interface ClusterNode {
	id: string;
	hostname: string;
	version: string;
	go_version: string;
	started_at: string;
	last_seen: string;
	leader: boolean;
	num_cpu: number;
	cpu_percent: number;
	heap_bytes: number;
	sys_bytes: number;
	goroutines: number;
	requests_per_sec: number;
	requests_total: number;
}

export interface ClusterStore {
	kind: "config_store" | "logs_store" | "cluster_bus";
	type: string;
	reachable: boolean;
	latency_ms: number;
	error?: string;
	version?: string;
	size_bytes?: number;
	pool?: { max_open: number; open: number; in_use: number; idle: number; wait_count: number; wait_ms: number; max_idle_closed: number };
	details?: Record<string, string | number>;
	active_queries?: { pid: number; state: string; wait_event?: string; duration_ms: number; query: string }[];
	top_statements?: { query: string; calls: number; mean_ms: number; max_ms: number; total_ms: number; rows: number }[];
	statements_error?: string;
}

export interface ClusterNodesResponse {
	enabled: boolean;
	self?: string;
	nodes?: ClusterNode[];
}

export interface ClusterStorageResponse {
	enabled: boolean;
	node?: string;
	stores?: ClusterStore[];
}

export interface ClusterMemoryNode {
	node: string;
	hostname: string;
	taken_at: string;
	structures: { name: string; kind: "collection" | "interned" | "view" | "table" | "cache"; entries: number; bytes: number; size_estimated: boolean }[];
}

export interface ClusterMemoryResponse {
	enabled: boolean;
	self: string;
	nodes: ClusterMemoryNode[];
	error?: string;
}

export interface ClusterSettingsResponse {
	enabled: boolean;
	redis?: string;
	channel_prefix?: string;
	reconcile_interval_s?: number;
	usage_interval_s?: number;
	heartbeat_interval_s?: number;
	heartbeat_ttl_s?: number;
	memory_interval_s?: number;
	leader_renew_s?: number;
	leader_ttl_s?: number;
	leader_election?: boolean;
}

export interface ClusterIncident {
	id: string;
	node: string;
	hostname: string;
	code: "store_unreachable" | "bus_unreachable" | "publish_failed" | "reconcile_failed" | "memory_high" | "node_lost" | "leader_acquired";
	category: "memory" | "delivery" | "database" | "cluster";
	severity: "info" | "warning" | "critical";
	params?: Record<string, string>;
	message?: string;
	count: number;
	started_at: string;
	last_seen: string;
	resolved_at?: string;
	orphaned?: boolean;
}

export interface ClusterIncidentsResponse {
	enabled: boolean;
	self?: string;
	incidents?: ClusterIncident[];
}

export const addonClusterApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		getClusterNodes: builder.query<ClusterNodesResponse, void>({ query: () => ({ url: "/cluster/nodes" }) }),
		getClusterStorage: builder.query<ClusterStorageResponse, void>({ query: () => ({ url: "/cluster/storage" }) }),
		getClusterMemory: builder.query<ClusterMemoryResponse, void>({ query: () => ({ url: "/cluster/memory" }) }),
		getClusterIncidents: builder.query<ClusterIncidentsResponse, void>({ query: () => ({ url: "/cluster/incidents" }) }),
		getClusterSettings: builder.query<ClusterSettingsResponse, void>({ query: () => ({ url: "/cluster/settings" }) }),
	}),
});

export const { useGetClusterNodesQuery, useGetClusterStorageQuery, useGetClusterMemoryQuery, useGetClusterSettingsQuery, useGetClusterIncidentsQuery } = addonClusterApi;

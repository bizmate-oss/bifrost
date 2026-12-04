package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

const (
	heartbeatEvery = 5 * time.Second
	heartbeatTTL   = 3 * heartbeatEvery
)

// NodeStats is what a node reports about itself on every heartbeat.
type NodeStats struct {
	ID             string    `json:"id"`
	Hostname       string    `json:"hostname"`
	Version        string    `json:"version"`
	GoVersion      string    `json:"go_version"`
	StartedAt      time.Time `json:"started_at"`
	LastSeen       time.Time `json:"last_seen"`
	Leader         bool      `json:"leader"`
	NumCPU         int       `json:"num_cpu"`
	CPUPercent     float64   `json:"cpu_percent"` // share of one core; can exceed 100 on several cores
	HeapBytes      uint64    `json:"heap_bytes"`
	SysBytes       uint64    `json:"sys_bytes"`
	Goroutines     int       `json:"goroutines"`
	RequestsPerSec float64   `json:"requests_per_sec"`
	RequestsTotal  uint64    `json:"requests_total"`
}

// sampler turns cumulative counters into rates between two heartbeats.
type sampler struct {
	at       time.Time
	cpu      time.Duration
	requests uint64
}

// next returns the CPU percentage and request rate since the previous sample and records this one.
func (s *sampler) next(now time.Time, cpu time.Duration, requests uint64) (cpuPct, rps float64) {
	if !s.at.IsZero() {
		if dt := now.Sub(s.at).Seconds(); dt > 0 {
			cpuPct = float64(cpu-s.cpu) / float64(time.Second) / dt * 100
			rps = float64(requests-s.requests) / dt
		}
	}
	s.at, s.cpu, s.requests = now, cpu, requests
	return cpuPct, rps
}

func processCPU() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// Status publishes this node's heartbeat and answers the cluster status routes.
type Status struct {
	bus       *Bus
	prefix    string
	version   string
	started   time.Time
	leader    func(context.Context) bool
	requests  func() uint64
	live      *livestore.Store
	opts      Options
	incidents *Incidents
	probes    []storeProbe
}

// storeProbe checks that one database answers.
type storeProbe struct {
	kind string // config_store or logs_store
	ping func(context.Context) error
}

func (st *Status) nodeKey(id string) string { return st.prefix + ":node:" + id }

// Run writes a heartbeat every heartbeatEvery until ctx ends. A stopped node drops out of the list
// when its key expires, within heartbeatTTL.
func (st *Status) Run(ctx context.Context) {
	go st.publishMemory(ctx)
	host, _ := os.Hostname()
	var smp sampler
	var wasLeader bool
	var peers map[string]bool // the nodes the leader saw on its last beat
	beat := func() {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		now := time.Now().UTC()
		total := st.requests()
		cpu, rps := smp.next(now, processCPU(), total)
		n := NodeStats{
			ID: st.bus.Node(), Hostname: host, Version: st.version, GoVersion: runtime.Version(),
			StartedAt: st.started, LastSeen: now, Leader: st.leader != nil && st.leader(ctx),
			NumCPU: runtime.NumCPU(), CPUPercent: cpu, HeapBytes: ms.HeapAlloc, SysBytes: ms.Sys,
			Goroutines: runtime.NumGoroutine(), RequestsPerSec: rps, RequestsTotal: total,
		}
		data, _ := json.Marshal(n)
		err := st.bus.client.Set(ctx, st.nodeKey(n.ID), data, heartbeatTTL).Err()
		if err != nil {
			st.bus.logger.Warn("[cluster] failed to write heartbeat: %v", err)
		}
		st.incidents.Condition("bus", err != nil, Incident{Code: CodeBusUnreachable, Category: CategoryDelivery, Severity: "critical", Message: errText(err)})
		st.checkMemory(&ms)
		st.checkStores(ctx)
		if n.Leader && !wasLeader {
			st.incidents.Event(Incident{Code: CodeLeaderAcquired, Category: CategoryCluster, Severity: "info"})
		}
		peers = st.checkPeers(ctx, n.Leader && wasLeader, peers)
		wasLeader = n.Leader
	}
	beat()
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			beat()
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// checkMemory opens a memory incident while the runtime uses over 90% of its memory limit
// (GOMEMLIMIT). Without a limit there is nothing to compare against and nothing is reported.
func (st *Status) checkMemory(ms *runtime.MemStats) {
	limit := debug.SetMemoryLimit(-1)
	if limit <= 0 || limit == math.MaxInt64 {
		return
	}
	used := ms.Sys - ms.HeapReleased
	st.incidents.Condition("memory", used > uint64(limit)/10*9, Incident{
		Code: CodeMemoryHigh, Category: CategoryMemory, Severity: "warning",
		Params: map[string]string{"used": strconv.FormatUint(used, 10), "limit": strconv.FormatInt(limit, 10)},
	})
}

// checkStores opens a database incident while a store does not answer a ping.
func (st *Status) checkStores(ctx context.Context) {
	for _, p := range st.probes {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := p.ping(c)
		cancel()
		st.incidents.Condition("store:"+p.kind, err != nil, Incident{
			Code: CodeStoreUnreachable, Category: CategoryDatabase, Severity: "critical",
			Params: map[string]string{"store": p.kind}, Message: errText(err),
		})
	}
}

// checkPeers, on the leader, records a node lost when a node seen on the previous beat has no
// heartbeat now. Only the leader checks, so each loss is recorded once. It returns the nodes seen
// now, or nil when this node is not the leader.
func (st *Status) checkPeers(ctx context.Context, compare bool, prev map[string]bool) map[string]bool {
	if st.leader == nil || !st.leader(ctx) {
		return nil
	}
	nodes, err := st.Nodes(ctx)
	if err != nil {
		return prev
	}
	cur := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		cur[n.ID] = true
	}
	if compare {
		for id := range prev {
			if !cur[id] {
				st.incidents.Event(Incident{Code: CodeNodeLost, Category: CategoryCluster, Severity: "warning",
					Params: map[string]string{"node": id, "hostname": st.lastHostname(id)}})
			}
		}
	}
	return cur
}

// lastHostname finds a lost node's hostname in its last memory snapshot, which outlives its
// heartbeat; empty when that is gone too.
func (st *Status) lastHostname(id string) string {
	var snap MemorySnapshot
	if data, err := st.bus.client.Get(context.Background(), st.memoryKey(id)).Bytes(); err == nil && json.Unmarshal(data, &snap) == nil {
		return snap.Hostname
	}
	return ""
}

// Nodes returns every node with a live heartbeat.
func (st *Status) Nodes(ctx context.Context) ([]NodeStats, error) {
	var keys []string
	iter := st.bus.client.Scan(ctx, 0, st.prefix+":node:*", 100).Iterator()
	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
	}
	if err := iter.Err(); err != nil {
		return nil, err
	}
	nodes := []NodeStats{}
	if len(keys) == 0 {
		return nodes, nil
	}
	vals, err := st.bus.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for _, v := range vals {
		s, ok := v.(string)
		if !ok {
			continue // expired between SCAN and MGET
		}
		var n NodeStats
		if json.Unmarshal([]byte(s), &n) == nil {
			nodes = append(nodes, n)
		}
	}
	return nodes, nil
}

// StatusHandler serves the read-only /api/cluster routes. With clustering off (st nil), nodes and
// settings answer {"enabled": false}; storage and memory describe this node alone.
type StatusHandler struct {
	st          *Status
	configStore configstore.ConfigStore
	logsStore   logstore.LogStore
	logsConfig  *logstore.Config
	live        *livestore.Store
}

// NewStatusHandler returns the handler; st is nil when clustering is off.
func NewStatusHandler(st *Status, cfg *lib.Config) *StatusHandler {
	return &StatusHandler{st: st, configStore: cfg.ConfigStore, logsStore: cfg.LogsStore, logsConfig: cfg.LogsStoreConfig, live: cfg.LiveStore}
}

// RegisterRoutes registers the routes behind the given (admin auth) middlewares.
func (h *StatusHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	r.GET("/api/cluster/nodes", lib.ChainMiddlewares(h.nodes, middlewares...))
	r.GET("/api/cluster/storage", lib.ChainMiddlewares(h.storage, middlewares...))
	r.GET("/api/cluster/memory", lib.ChainMiddlewares(h.memory, middlewares...))
	r.GET("/api/cluster/settings", lib.ChainMiddlewares(h.settings, middlewares...))
	r.GET("/api/cluster/incidents", lib.ChainMiddlewares(h.incidents, middlewares...))
}

func (h *StatusHandler) incidents(ctx *fasthttp.RequestCtx) {
	if h.st == nil {
		handlers.SendJSON(ctx, map[string]any{"enabled": false})
		return
	}
	nodes, err := h.st.Nodes(ctx)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadGateway, fmt.Sprintf("failed to list cluster nodes: %v", err))
		return
	}
	live := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		live[n.ID] = true
	}
	list, err := h.st.incidents.List(ctx, 500, live)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadGateway, fmt.Sprintf("failed to list incidents: %v", err))
		return
	}
	handlers.SendJSON(ctx, map[string]any{"enabled": true, "self": h.st.bus.Node(), "incidents": list})
}

func (h *StatusHandler) memory(ctx *fasthttp.RequestCtx) {
	if h.st == nil {
		snap := memorySnapshot("local", h.live)
		handlers.SendJSON(ctx, map[string]any{"enabled": false, "self": snap.Node, "nodes": []MemorySnapshot{snap}})
		return
	}
	nodes, err := h.st.Memory(ctx)
	if err != nil {
		// This node's own snapshot is still worth showing when peers cannot be read.
		handlers.SendJSON(ctx, map[string]any{"enabled": true, "self": h.st.bus.Node(), "nodes": nodes, "error": err.Error()})
		return
	}
	handlers.SendJSON(ctx, map[string]any{"enabled": true, "self": h.st.bus.Node(), "nodes": nodes})
}

func (h *StatusHandler) settings(ctx *fasthttp.RequestCtx) {
	if h.st == nil {
		handlers.SendJSON(ctx, map[string]any{"enabled": false})
		return
	}
	o := h.st.opts
	handlers.SendJSON(ctx, map[string]any{
		"enabled":              true,
		"redis":                redactRedisURL(o.RedisURL),
		"channel_prefix":       o.Prefix,
		"reconcile_interval_s": o.ReconcileEvery.Seconds(),
		"usage_interval_s":     o.UsageEvery.Seconds(),
		"heartbeat_interval_s": heartbeatEvery.Seconds(),
		"heartbeat_ttl_s":      heartbeatTTL.Seconds(),
		"memory_interval_s":    memoryEvery.Seconds(),
		"leader_renew_s":       leaderRenew.Seconds(),
		"leader_ttl_s":         leaderTTL.Seconds(),
		"leader_election":      h.st.leader != nil,
	})
}

// redactRedisURL drops the password from a Redis URL.
func redactRedisURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(invalid url)"
	}
	return u.Redacted()
}

func (h *StatusHandler) nodes(ctx *fasthttp.RequestCtx) {
	if h.st == nil {
		handlers.SendJSON(ctx, map[string]any{"enabled": false})
		return
	}
	nodes, err := h.st.Nodes(ctx)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadGateway, fmt.Sprintf("failed to list cluster nodes: %v", err))
		return
	}
	handlers.SendJSON(ctx, map[string]any{"enabled": true, "self": h.st.bus.Node(), "nodes": nodes})
}

// StoreStatus describes one backing store as this node sees it.
type StoreStatus struct {
	Kind      string         `json:"kind"`
	Type      string         `json:"type"`
	Reachable bool           `json:"reachable"`
	LatencyMs float64        `json:"latency_ms"`
	Error     string         `json:"error,omitempty"`
	Version   string         `json:"version,omitempty"`
	SizeBytes int64          `json:"size_bytes,omitempty"`
	Pool      *PoolStats     `json:"pool,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	// Slow queries, Postgres only: statements running for over activeQueryMin right now, and the
	// slowest statements on average from pg_stat_statements when that extension is installed.
	ActiveQueries   []ActiveQuery    `json:"active_queries,omitempty"`
	TopStatements   []StatementStats `json:"top_statements,omitempty"`
	StatementsError string           `json:"statements_error,omitempty"` // why top_statements is empty
}

// PoolStats is this node's database connection pool.
type PoolStats struct {
	MaxOpen      int     `json:"max_open"`
	Open         int     `json:"open"`
	InUse        int     `json:"in_use"`
	Idle         int     `json:"idle"`
	WaitCount    int64   `json:"wait_count"`
	WaitMs       float64 `json:"wait_ms"`
	MaxIdleClose int64   `json:"max_idle_closed"`
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (h *StatusHandler) storage(ctx *fasthttp.RequestCtx) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stores := []StoreStatus{sqlStoreStatus(c, "config_store", h.configStore.DB())}
	if h.logsStore != nil {
		stores = append(stores, h.logsStoreStatus(c))
	}
	if h.st == nil {
		handlers.SendJSON(ctx, map[string]any{"enabled": false, "stores": stores})
		return
	}
	stores = append(stores, h.redisStatus(c))
	handlers.SendJSON(ctx, map[string]any{"enabled": true, "node": h.st.bus.Node(), "stores": stores})
}

// logsStoreStatus reports the logs store as a SQL store when it exposes its database (SQLite and
// Postgres, hybrid included), otherwise by ping alone.
func (h *StatusHandler) logsStoreStatus(ctx context.Context) StoreStatus {
	if sq, ok := h.logsStore.(interface {
		ScopedDB(context.Context) *gorm.DB
	}); ok {
		if db := sq.ScopedDB(context.Background()); db != nil {
			return sqlStoreStatus(ctx, "logs_store", db)
		}
	}
	s := StoreStatus{Kind: "logs_store"}
	if h.logsConfig != nil {
		s.Type = string(h.logsConfig.Type)
	}
	t := time.Now()
	if err := h.logsStore.Ping(ctx); err != nil {
		s.Error = err.Error()
		return s
	}
	s.Reachable, s.LatencyMs = true, ms(time.Since(t))
	return s
}

func (h *StatusHandler) redisStatus(ctx context.Context) StoreStatus {
	s := StoreStatus{Kind: "cluster_bus", Type: "redis"}
	t := time.Now()
	info, err := h.st.bus.client.Info(ctx, "server", "memory", "clients").Result()
	if err != nil {
		s.Error = err.Error()
		return s
	}
	s.Reachable, s.LatencyMs = true, ms(time.Since(t))
	fields := parseRedisInfo(info)
	s.Version = fields["redis_version"]
	s.Details = map[string]any{}
	for _, k := range []string{"used_memory_human", "maxmemory_human", "connected_clients", "uptime_in_seconds"} {
		if v, ok := fields[k]; ok {
			s.Details[k] = v
		}
	}
	return s
}

// parseRedisInfo reads the key:value lines of an INFO reply.
func parseRedisInfo(info string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(info, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}

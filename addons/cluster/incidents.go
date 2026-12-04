package cluster

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	incidentsMax     = 1000 // the cluster keeps this many incidents; the oldest go first
	incidentsPending = 200  // unwritten changes a node holds while Redis is unreachable
	incidentsFlush   = 2 * time.Second
)

// Incident categories, as the Incidents page groups them.
const (
	CategoryMemory   = "memory"
	CategoryDelivery = "delivery"
	CategoryDatabase = "database"
	CategoryCluster  = "cluster"
)

// Incident codes; the UI translates a code with its params.
const (
	CodeStoreUnreachable = "store_unreachable" // params: store
	CodeBusUnreachable   = "bus_unreachable"
	CodePublishFailed    = "publish_failed"
	CodeReconcileFailed  = "reconcile_failed" // params: count
	CodeMemoryHigh       = "memory_high"      // params: used, limit (bytes)
	CodeNodeLost         = "node_lost"        // params: node, hostname
	CodeLeaderAcquired   = "leader_acquired"
)

// Incident is one condition a node saw. A condition incident stays open until the node sees it
// recover; an event (a node lost, a new leader) is resolved when it is recorded.
type Incident struct {
	ID         string            `json:"id"`
	Node       string            `json:"node"`
	Hostname   string            `json:"hostname"`
	Code       string            `json:"code"`
	Category   string            `json:"category"`
	Severity   string            `json:"severity"` // info, warning or critical
	Params     map[string]string `json:"params,omitempty"`
	Message    string            `json:"message,omitempty"` // the last error seen, as the node logged it
	Count      int               `json:"count"`             // how many times the node saw the condition while open
	StartedAt  time.Time         `json:"started_at"`
	LastSeen   time.Time         `json:"last_seen"`
	ResolvedAt *time.Time        `json:"resolved_at,omitempty"`
	Orphaned   bool              `json:"orphaned,omitempty"` // set on read: open, but its node has no heartbeat
}

// report is one observation: key names a condition (empty for an event), failing says whether it
// holds now.
type report struct {
	key     string
	failing bool
	inc     Incident
}

// Incidents records this node's incidents in Redis. Reports arrive on a channel and one goroutine
// owns all state, so any goroutine can report without locking.
type Incidents struct {
	reports chan report
	client  *redis.Client
	hashKey string
	index   string
	node    string
	host    string
	open    map[string]*Incident // condition key -> its open incident; only run touches it
	pending []Incident           // changes not yet written; only run touches it
}

// NewIncidents returns the recorder for node. Run starts it.
func NewIncidents(client *redis.Client, prefix, node string) *Incidents {
	host, _ := os.Hostname()
	return &Incidents{
		reports: make(chan report, 256),
		client:  client,
		hashKey: prefix + ":incidents",
		index:   prefix + ":incidents:index",
		node:    node,
		host:    host,
		open:    map[string]*Incident{},
	}
}

// Condition reports whether the condition named key holds now. It never blocks: when the queue
// is full the observation is dropped, and the next one carries the same state.
func (in *Incidents) Condition(key string, failing bool, inc Incident) {
	select {
	case in.reports <- report{key: key, failing: failing, inc: inc}:
	default:
	}
}

// Event records a one-off incident, resolved as it is recorded.
func (in *Incidents) Event(inc Incident) { in.Condition("", true, inc) }

// Run applies reports and writes changes every incidentsFlush until ctx ends.
func (in *Incidents) Run(ctx context.Context) {
	t := time.NewTicker(incidentsFlush)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-in.reports:
			in.apply(r, time.Now().UTC())
		case <-t.C:
			in.flush(ctx)
		}
	}
}

// apply turns one observation into a change to write: a new incident, an update to an open one,
// or its resolution.
func (in *Incidents) apply(r report, now time.Time) {
	if r.key == "" {
		inc := in.fill(r.inc, now)
		inc.ResolvedAt = &now
		in.queue(inc)
		return
	}
	cur, open := in.open[r.key]
	switch {
	case r.failing && !open:
		inc := in.fill(r.inc, now)
		in.open[r.key] = &inc
		in.queue(inc)
	case r.failing && open:
		cur.Count++
		cur.LastSeen = now
		if r.inc.Message != "" {
			cur.Message = r.inc.Message
		}
		if r.inc.Params != nil {
			cur.Params = r.inc.Params
		}
		in.queue(*cur)
	case !r.failing && open:
		cur.ResolvedAt = &now
		in.queue(*cur)
		delete(in.open, r.key)
	}
}

func (in *Incidents) fill(inc Incident, now time.Time) Incident {
	inc.ID, inc.Node, inc.Hostname = uuid.NewString(), in.node, in.host
	inc.StartedAt, inc.LastSeen, inc.Count = now, now, 1
	return inc
}

// queue keeps the latest version of each changed incident, dropping the oldest changes past
// incidentsPending.
func (in *Incidents) queue(inc Incident) {
	for i := range in.pending {
		if in.pending[i].ID == inc.ID {
			in.pending[i] = inc
			return
		}
	}
	in.pending = append(in.pending, inc)
	if len(in.pending) > incidentsPending {
		in.pending = in.pending[len(in.pending)-incidentsPending:]
	}
}

// flush writes pending changes and trims the cluster's list to incidentsMax. On failure the
// changes stay pending for the next flush.
func (in *Incidents) flush(ctx context.Context) {
	if len(in.pending) == 0 {
		return
	}
	pipe := in.client.TxPipeline()
	for _, inc := range in.pending {
		data, _ := json.Marshal(inc)
		pipe.HSet(ctx, in.hashKey, inc.ID, data)
		pipe.ZAddNX(ctx, in.index, redis.Z{Score: float64(inc.StartedAt.UnixMilli()), Member: inc.ID})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return
	}
	in.pending = in.pending[:0]
	if n, err := in.client.ZCard(ctx, in.index).Result(); err == nil && n > incidentsMax {
		if old, err := in.client.ZPopMin(ctx, in.index, n-incidentsMax).Result(); err == nil && len(old) > 0 {
			ids := make([]string, len(old))
			for i, z := range old {
				ids[i], _ = z.Member.(string)
			}
			in.client.HDel(ctx, in.hashKey, ids...)
		}
	}
}

// List returns the newest limit incidents, newest first, marking open ones whose node is gone.
func (in *Incidents) List(ctx context.Context, limit int64, live map[string]bool) ([]Incident, error) {
	ids, err := in.client.ZRevRange(ctx, in.index, 0, limit-1).Result()
	if err != nil || len(ids) == 0 {
		return []Incident{}, err
	}
	vals, err := in.client.HMGet(ctx, in.hashKey, ids...).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Incident, 0, len(vals))
	for _, v := range vals {
		var inc Incident
		if s, ok := v.(string); ok && json.Unmarshal([]byte(s), &inc) == nil {
			inc.Orphaned = inc.ResolvedAt == nil && !live[inc.Node]
			out = append(out, inc)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

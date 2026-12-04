package cluster

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/maximhq/bifrost/framework/livestore"
)

const (
	memoryEvery = 30 * time.Second
	memoryTTL   = 3 * memoryEvery
)

// Structure is one live-store structure in a node's memory snapshot.
type Structure struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Entries       int    `json:"entries"`
	Bytes         int64  `json:"bytes"`
	SizeEstimated bool   `json:"size_estimated"`
}

// MemorySnapshot is what one node keeps in its live store.
type MemorySnapshot struct {
	Node       string      `json:"node"`
	Hostname   string      `json:"hostname"`
	TakenAt    time.Time   `json:"taken_at"`
	Structures []Structure `json:"structures"`
}

// memorySnapshot reads the live store's structures; its cost is bounded by the default sample size.
func memorySnapshot(node string, live *livestore.Store) MemorySnapshot {
	host, _ := os.Hostname()
	snap := MemorySnapshot{Node: node, Hostname: host, TakenAt: time.Now().UTC(), Structures: []Structure{}}
	if live == nil {
		return snap
	}
	for _, st := range live.Snapshot(0) {
		snap.Structures = append(snap.Structures, Structure{Name: st.Name, Kind: string(st.Kind), Entries: st.Entries, Bytes: st.Bytes, SizeEstimated: st.SizeEstimated})
	}
	return snap
}

func (st *Status) memoryKey(id string) string { return st.prefix + ":memory:" + id }

// publishMemory writes this node's snapshot every memoryEvery until ctx ends, so any node can
// show every node's memory. A stopped node's snapshot expires within memoryTTL.
func (st *Status) publishMemory(ctx context.Context) {
	publish := func() {
		data, _ := json.Marshal(memorySnapshot(st.bus.Node(), st.live))
		if err := st.bus.client.Set(ctx, st.memoryKey(st.bus.Node()), data, memoryTTL).Err(); err != nil {
			st.bus.logger.Warn("[cluster] failed to publish memory snapshot: %v", err)
		}
	}
	publish()
	t := time.NewTicker(memoryEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			publish()
		}
	}
}

// Memory returns every node's last published snapshot, with this node's taken now.
func (st *Status) Memory(ctx context.Context) ([]MemorySnapshot, error) {
	self := st.bus.Node()
	out := []MemorySnapshot{memorySnapshot(self, st.live)}
	var keys []string
	iter := st.bus.client.Scan(ctx, 0, st.prefix+":memory:*", 100).Iterator()
	for iter.Next(ctx) {
		if iter.Val() != st.memoryKey(self) {
			keys = append(keys, iter.Val())
		}
	}
	if err := iter.Err(); err != nil || len(keys) == 0 {
		return out, err
	}
	vals, err := st.bus.client.MGet(ctx, keys...).Result()
	if err != nil {
		return out, err
	}
	for _, v := range vals {
		var snap MemorySnapshot
		if s, ok := v.(string); ok && json.Unmarshal([]byte(s), &snap) == nil {
			out = append(out, snap)
		}
	}
	return out, nil
}

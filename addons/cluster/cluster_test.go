package cluster

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/stretchr/testify/require"
)

func TestIsConfigWrite(t *testing.T) {
	cases := []struct {
		method, path string
		status       int
		want         bool
	}{
		{"PUT", "/api/providers/openai", 200, true},
		{"POST", "/api/governance/virtual-keys", 201, true},
		{"DELETE", "/api/mcp/client/x", 204, true},
		{"GET", "/api/providers", 200, false},
		{"PUT", "/api/providers/openai", 400, false},
		{"POST", "/api/session/login", 200, false},
		{"POST", "/api/logs/search", 200, false},
		{"POST", "/v1/chat/completions", 200, false},
	}
	for _, c := range cases {
		require.Equal(t, c.want, isConfigWrite(c.method, c.path, c.status), "%s %s %d", c.method, c.path, c.status)
	}
}

func TestCounterLocalDelta(t *testing.T) {
	var c counter[int64]
	require.Equal(t, int64(10), c.localDelta(10, 1), "first window: everything is local")
	c.addPeer(5, 1)
	require.Equal(t, int64(3), c.localDelta(18, 1), "18 = 10 seen + 5 from a peer + 3 local")
	require.Equal(t, int64(0), c.localDelta(18, 1))
	// Window reset: the counter restarted; peer additions in the new window are not local.
	c.addPeer(2, 2)
	require.Equal(t, int64(4), c.localDelta(6, 2))
	// A peer addition from an old window does not discount the new one.
	c.addPeer(9, 1)
	require.Equal(t, int64(1), c.localDelta(7, 2))
	// Going back to an older window reports nothing.
	require.Equal(t, int64(0), c.localDelta(50, 1))
}

// fakeUsage is a governance store holding one budget and one rate limit.
type fakeUsage struct {
	budget tables.TableBudget
	limit  tables.TableRateLimit
}

func newFakeUsage(window time.Time) *fakeUsage {
	return &fakeUsage{
		budget: tables.TableBudget{ID: "b", LastReset: window},
		limit:  tables.TableRateLimit{ID: "r", TokenLastReset: window, RequestLastReset: window},
	}
}

func (f *fakeUsage) GetGovernanceUsageData(context.Context) *governance.GovernanceData {
	b, r := f.budget, f.limit
	return &governance.GovernanceData{
		Budgets:    map[string]*tables.TableBudget{"b": &b},
		RateLimits: map[string]*tables.TableRateLimit{"r": &r},
	}
}

func (f *fakeUsage) BumpBudgetUsageBy(_ context.Context, _ string, d float64) error {
	f.budget.CurrentUsage += d
	return nil
}

func (f *fakeUsage) BumpRateLimitUsageBy(_ context.Context, _ string, t, r int64) error {
	f.limit.TokenCurrentUsage += t
	f.limit.RequestCurrentUsage += r
	return nil
}

// node is one simulated gateway: its store and the exchange's counters.
type node struct {
	store            *fakeUsage
	ex               *UsageExchange
	budgets          map[string]*counter[float64]
	tokens, requests map[string]*counter[int64]
}

func newNode(window time.Time) *node {
	n := &node{store: newFakeUsage(window), budgets: map[string]*counter[float64]{}, tokens: map[string]*counter[int64]{}, requests: map[string]*counter[int64]{}}
	n.ex = &UsageExchange{store: n.store}
	n.ex.collect(context.Background(), n.budgets, n.tokens, n.requests)
	return n
}

func (n *node) serve(cost float64, tokens int64) {
	n.store.budget.CurrentUsage += cost
	n.store.limit.TokenCurrentUsage += tokens
	n.store.limit.RequestCurrentUsage++
}

// exchange runs one report round: every node reports, every other node applies.
func exchange(nodes ...*node) {
	ctx := context.Background()
	reports := make([]*usageReport, len(nodes))
	for i, n := range nodes {
		reports[i] = n.ex.collect(ctx, n.budgets, n.tokens, n.requests)
	}
	for i, r := range reports {
		if r == nil {
			continue
		}
		for j, n := range nodes {
			if i != j {
				n.ex.apply(ctx, r, n.budgets, n.tokens, n.requests)
			}
		}
	}
}

func TestUsageExchangeConverges(t *testing.T) {
	w := time.Unix(1_700_000_000, 0)
	a, b, c := newNode(w), newNode(w), newNode(w)

	a.serve(1.5, 100)
	b.serve(2.0, 50)
	exchange(a, b, c)
	for _, n := range []*node{a, b, c} {
		require.InDelta(t, 3.5, n.store.budget.CurrentUsage, 1e-9)
		require.Equal(t, int64(150), n.store.limit.TokenCurrentUsage)
		require.Equal(t, int64(2), n.store.limit.RequestCurrentUsage)
	}

	// Several more rounds with no traffic must not echo usage back and forth.
	for range 5 {
		exchange(a, b, c)
	}
	require.InDelta(t, 3.5, c.store.budget.CurrentUsage, 1e-9)
	require.Equal(t, int64(2), c.store.limit.RequestCurrentUsage)

	// Traffic on every node in the same round.
	a.serve(1, 10)
	b.serve(1, 10)
	c.serve(1, 10)
	exchange(a, b, c)
	exchange(a, b, c)
	for _, n := range []*node{a, b, c} {
		require.InDelta(t, 6.5, n.store.budget.CurrentUsage, 1e-9)
		require.Equal(t, int64(5), n.store.limit.RequestCurrentUsage)
	}
}

func TestUsageExchangeDropsOtherWindows(t *testing.T) {
	w := time.Unix(1_700_000_000, 0)
	a, b := newNode(w), newNode(w)
	// b's window resets before a's report arrives: a's old-window usage must not land in it.
	next := w.Add(time.Hour)
	b.store.budget = tables.TableBudget{ID: "b", LastReset: next}
	b.store.limit = tables.TableRateLimit{ID: "r", TokenLastReset: next, RequestLastReset: next}
	a.serve(4, 40)
	exchange(a, b)
	require.Zero(t, b.store.budget.CurrentUsage)
	require.Zero(t, b.store.limit.TokenCurrentUsage)

	// Once both are in the new window, usage flows again.
	a.store.budget = tables.TableBudget{ID: "b", LastReset: next}
	a.store.limit = tables.TableRateLimit{ID: "r", TokenLastReset: next, RequestLastReset: next}
	a.serve(1, 10)
	b.serve(2, 20)
	exchange(a, b)
	require.InDelta(t, 3, a.store.budget.CurrentUsage, 1e-9)
	require.InDelta(t, 3, b.store.budget.CurrentUsage, 1e-9)
	require.Equal(t, int64(30), b.store.limit.TokenCurrentUsage)
}

func TestLeaderElection(t *testing.T) {
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)
	cs, err := configstore.NewConfigStore(context.Background(), &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, logger)
	require.NoError(t, err)
	ctx := context.Background()
	a, err := NewLeader(cs, logger)
	require.NoError(t, err)
	b, err := NewLeader(cs, logger)
	require.NoError(t, err)

	a.tick(ctx)
	b.tick(ctx)
	require.True(t, a.IsLeader(ctx))
	require.False(t, b.IsLeader(ctx), "only one node holds the lease")

	a.tick(ctx) // renewal keeps it
	b.tick(ctx)
	require.True(t, a.IsLeader(ctx))
	require.False(t, b.IsLeader(ctx))

	// The leader stops: once its lease expires the next node takes over.
	err = cs.DB().Exec("UPDATE distributed_locks SET expires_at = ? WHERE lock_key = ?", time.Now().UTC().Add(-time.Second), leaderLockKey).Error
	require.NoError(t, err)
	b.tick(ctx)
	require.True(t, b.IsLeader(ctx))
	a.tick(ctx) // the old leader finds its lease gone
	require.False(t, a.IsLeader(ctx))
}

func TestSamplerRates(t *testing.T) {
	var s sampler
	t0 := time.Unix(100, 0)
	if cpu, rps := s.next(t0, time.Second, 10); cpu != 0 || rps != 0 {
		t.Fatalf("first sample must report zero, got cpu=%v rps=%v", cpu, rps)
	}
	cpu, rps := s.next(t0.Add(2*time.Second), 2*time.Second, 30)
	if cpu != 50 || rps != 10 {
		t.Fatalf("want cpu=50 rps=10, got cpu=%v rps=%v", cpu, rps)
	}
}

func TestParseRedisInfo(t *testing.T) {
	got := parseRedisInfo("# Server\r\nredis_version:7.2.4\r\n# Memory\r\nused_memory_human:1.2M\r\n")
	if got["redis_version"] != "7.2.4" || got["used_memory_human"] != "1.2M" || len(got) != 2 {
		t.Fatalf("unexpected parse: %v", got)
	}
}

func TestRedactRedisURL(t *testing.T) {
	for in, want := range map[string]string{
		"redis://:s3cret@redis:6379/0":     "redis://:xxxxx@redis:6379/0",
		"redis://user:s3cret@redis:6379/0": "redis://user:xxxxx@redis:6379/0",
		"redis://redis:6379/0":             "redis://redis:6379/0",
	} {
		if got := redactRedisURL(in); got != want || strings.Contains(got, "s3cret") {
			t.Errorf("redactRedisURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIncidentLifecycle(t *testing.T) {
	in := NewIncidents(nil, "p", "node-a")
	now := time.Unix(1000, 0).UTC()
	db := Incident{Code: CodeStoreUnreachable, Category: CategoryDatabase, Severity: "critical"}

	in.apply(report{key: "store:x", failing: false, inc: db}, now) // healthy, nothing open: no-op
	if len(in.pending) != 0 {
		t.Fatalf("a healthy condition must record nothing, got %d", len(in.pending))
	}
	db.Message = "dial tcp: refused"
	in.apply(report{key: "store:x", failing: true, inc: db}, now)
	db.Message = "timeout"
	in.apply(report{key: "store:x", failing: true, inc: db}, now.Add(5*time.Second))
	if len(in.pending) != 1 || in.pending[0].Count != 2 || in.pending[0].Message != "timeout" || in.pending[0].ResolvedAt != nil {
		t.Fatalf("repeated failures must update one open incident, got %+v", in.pending)
	}
	id := in.pending[0].ID
	in.apply(report{key: "store:x", failing: false}, now.Add(10*time.Second))
	if len(in.pending) != 1 || in.pending[0].ID != id || in.pending[0].ResolvedAt == nil || len(in.open) != 0 {
		t.Fatalf("recovery must resolve the same incident, got %+v open=%d", in.pending, len(in.open))
	}
	in.apply(report{key: "store:x", failing: true, inc: db}, now.Add(20*time.Second))
	if len(in.pending) != 2 || in.pending[1].ID == id {
		t.Fatalf("a new failure after recovery must open a new incident, got %+v", in.pending)
	}

	in.pending = nil
	in.apply(report{inc: Incident{Code: CodeNodeLost}}, now)
	if len(in.pending) != 1 || in.pending[0].ResolvedAt == nil || in.pending[0].Node != "node-a" {
		t.Fatalf("an event must be recorded resolved, got %+v", in.pending)
	}
	for i := 0; i < incidentsPending+10; i++ {
		in.apply(report{inc: Incident{Code: CodeNodeLost}}, now)
	}
	if len(in.pending) != incidentsPending {
		t.Fatalf("pending must be capped at %d, got %d", incidentsPending, len(in.pending))
	}
}

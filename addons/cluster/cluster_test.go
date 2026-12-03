package cluster

import (
	"context"
	"path/filepath"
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

package cluster

import (
	"context"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/plugins/governance"
)

// UsageStore is the part of the governance store the usage exchange needs.
// *governance.LocalGovernanceStore implements it.
type UsageStore interface {
	GetGovernanceUsageData(ctx context.Context) *governance.GovernanceData
	BumpBudgetUsageBy(ctx context.Context, budgetID string, delta float64) error
	BumpRateLimitUsageBy(ctx context.Context, rateLimitID string, tokenDelta, requestDelta int64) error
}

// usageReport is one node's usage since its previous report. Each delta carries the window it
// was counted in (the counter's last reset, Unix nanoseconds), so a peer in another window drops it.
type usageReport struct {
	Budgets    []budgetDelta    `json:"budgets,omitempty"`
	RateLimits []rateLimitDelta `json:"rate_limits,omitempty"`
}

type budgetDelta struct {
	ID     string  `json:"id"`
	Delta  float64 `json:"d"`
	Window int64   `json:"w"`
}

type rateLimitDelta struct {
	ID            string `json:"id"`
	Tokens        int64  `json:"t"`
	TokensWindow  int64  `json:"tw"`
	Requests      int64  `json:"r"`
	RequestWindow int64  `json:"rw"`
}

// counter tracks one usage dimension between reports: the value and window last seen, and what
// peers added since in which window. Peer additions are not this node's own usage.
type counter[N int64 | float64] struct {
	seen       N
	window     int64
	peers      N
	peerWindow int64
}

// addPeer records a peer's addition counted in window.
func (c *counter[N]) addPeer(d N, window int64) {
	if c.peerWindow != window {
		c.peers, c.peerWindow = 0, window
	}
	c.peers += d
}

// localDelta returns this node's own usage since the last call and records cur as seen. After a
// window change the counter restarted from zero, so everything in it beyond peer additions in
// that window is local.
func (c *counter[N]) localDelta(cur N, window int64) N {
	var peers N
	if c.peerWindow == window {
		peers = c.peers
	}
	var d N
	switch {
	case window == c.window:
		d = cur - c.seen - peers
	case window > c.window:
		d = cur - peers
	}
	c.seen, c.window, c.peers, c.peerWindow = cur, window, 0, 0
	if d < 0 {
		return 0
	}
	return d
}

// UsageExchange shares budget and rate-limit usage between nodes. All of its state is owned by
// the one goroutine Run starts.
type UsageExchange struct {
	store   UsageStore
	bus     *Bus
	logger  schemas.Logger
	inbound chan *usageReport
}

// NewUsageExchange returns an exchange over store.
func NewUsageExchange(store UsageStore, bus *Bus, logger schemas.Logger) *UsageExchange {
	return &UsageExchange{store: store, bus: bus, logger: logger, inbound: make(chan *usageReport, 256)}
}

// Receive queues a peer's report. It never blocks; a dropped report undercounts briefly and the
// database dump converges the counters.
func (u *UsageExchange) Receive(r *usageReport) {
	select {
	case u.inbound <- r:
	default:
	}
}

// Run reports local usage every interval and applies peer reports, until ctx ends.
func (u *UsageExchange) Run(ctx context.Context, interval time.Duration) {
	budgets := map[string]*counter[float64]{}
	tokens := map[string]*counter[int64]{}
	requests := map[string]*counter[int64]{}
	u.collect(ctx, budgets, tokens, requests) // baseline: usage loaded at boot is not new
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-u.inbound:
			u.apply(ctx, r, budgets, tokens, requests)
		case <-tick.C:
			if report := u.collect(ctx, budgets, tokens, requests); report != nil {
				u.bus.Publish(ctx, envelope{Usage: report})
			}
		}
	}
}

func getCounter[N int64 | float64](m map[string]*counter[N], id string) *counter[N] {
	c, ok := m[id]
	if !ok {
		c = &counter[N]{}
		m[id] = c
	}
	return c
}

// collect builds the report of local usage since the previous call, or nil when there is none.
func (u *UsageExchange) collect(ctx context.Context, budgets map[string]*counter[float64], tokens, requests map[string]*counter[int64]) *usageReport {
	data := u.store.GetGovernanceUsageData(ctx)
	if data == nil {
		return nil
	}
	report := &usageReport{}
	for id, b := range data.Budgets {
		w := b.LastReset.UnixNano()
		if d := getCounter(budgets, id).localDelta(b.CurrentUsage, w); d > 1e-12 {
			report.Budgets = append(report.Budgets, budgetDelta{ID: id, Delta: d, Window: w})
		}
	}
	for id, rl := range data.RateLimits {
		tw, rw := rl.TokenLastReset.UnixNano(), rl.RequestLastReset.UnixNano()
		t := getCounter(tokens, id).localDelta(rl.TokenCurrentUsage, tw)
		r := getCounter(requests, id).localDelta(rl.RequestCurrentUsage, rw)
		if t > 0 || r > 0 {
			report.RateLimits = append(report.RateLimits, rateLimitDelta{ID: id, Tokens: t, TokensWindow: tw, Requests: r, RequestWindow: rw})
		}
	}
	if len(report.Budgets) == 0 && len(report.RateLimits) == 0 {
		return nil
	}
	return report
}

// apply adds a peer's usage to the local counters that are in the same window.
func (u *UsageExchange) apply(ctx context.Context, r *usageReport, budgets map[string]*counter[float64], tokens, requests map[string]*counter[int64]) {
	data := u.store.GetGovernanceUsageData(ctx)
	if data == nil {
		return
	}
	for _, b := range r.Budgets {
		local, ok := data.Budgets[b.ID]
		if !ok || local.LastReset.UnixNano() != b.Window {
			continue
		}
		if err := u.store.BumpBudgetUsageBy(ctx, b.ID, b.Delta); err == nil {
			getCounter(budgets, b.ID).addPeer(b.Delta, b.Window)
		}
	}
	for _, rl := range r.RateLimits {
		local, ok := data.RateLimits[rl.ID]
		if !ok {
			continue
		}
		var t, q int64
		if local.TokenLastReset.UnixNano() == rl.TokensWindow {
			t = rl.Tokens
		}
		if local.RequestLastReset.UnixNano() == rl.RequestWindow {
			q = rl.Requests
		}
		if t == 0 && q == 0 {
			continue
		}
		if err := u.store.BumpRateLimitUsageBy(ctx, rl.ID, t, q); err == nil {
			getCounter(tokens, rl.ID).addPeer(t, rl.TokensWindow)
			getCounter(requests, rl.ID).addPeer(q, rl.RequestWindow)
		}
	}
}

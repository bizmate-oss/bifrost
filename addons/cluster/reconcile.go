package cluster

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
)

// refreshedKinds are the live-store collections a reconcile re-reads, parents before children.
var refreshedKinds = []livestore.Kind{
	livestore.KindProvider, livestore.KindProviderKey, livestore.KindMCPClient,
	livestore.KindCustomer, livestore.KindTeam, livestore.KindBudget, livestore.KindRateLimit,
	livestore.KindVirtualKey, livestore.KindModelConfig, livestore.KindVirtualMCP,
	livestore.KindAgent, livestore.KindRoutingRule, livestore.KindModelRouter,
	livestore.KindPrompt, livestore.KindPromptVersion, livestore.KindPricingOverride,
	livestore.KindWebhookEndpoint, livestore.KindMCPUserDiscovery,
}

type fingerprint [32]byte

func hashOf(v any) fingerprint {
	data, _ := json.Marshal(v)
	return sha256.Sum256(data)
}

// snapshot holds fingerprints of the in-memory records whose changes need more than a live-store
// refresh: provider clients, MCP connections and agent registrations.
type snapshot struct {
	providers map[schemas.ModelProvider]fingerprint
	mcp       map[string]fingerprint
	agents    map[string]fingerprint
}

func takeSnapshot(live *livestore.Store) snapshot {
	s := snapshot{providers: map[schemas.ModelProvider]fingerprint{}, mcp: map[string]fingerprint{}, agents: map[string]fingerprint{}}
	keys := map[schemas.ModelProvider][]*registry.ProviderKey{}
	live.Collections.ProviderKeys.Range(func(k *registry.ProviderKey) bool {
		keys[k.Provider] = append(keys[k.Provider], k)
		return true
	})
	live.Collections.Providers.Range(func(p *registry.Provider) bool {
		ks := keys[p.Name]
		slices.SortFunc(ks, func(a, b *registry.ProviderKey) int { return strings.Compare(a.Key.ID, b.Key.ID) })
		s.providers[p.Name] = hashOf([]any{p.Config, p.BudgetID, p.RateLimitID, ks})
		return true
	})
	live.Collections.MCPClients.Range(func(c *registry.MCPClient) bool {
		s.mcp[c.Config.ID] = hashOf(c.Config)
		return true
	})
	live.Collections.Agents.Range(func(a *registry.Agent) bool {
		s.agents[a.Name] = hashOf(a)
		return true
	})
	return s
}

// settings holds fingerprints of the database-backed settings that live outside the live store.
// It is owned by the reconciler goroutine.
type settings struct {
	initialized bool
	client      fingerprint
	proxy       fingerprint
	complexity  fingerprint
	framework   fingerprint
	plugins     map[string]fingerprint
}

// Reconciler brings this node's in-memory state in line with the shared database.
type Reconciler struct {
	s       *server.BifrostHTTPServer
	logger  *warnCounter
	trigger chan configEvent
	// done, when set, hears how many steps of each reconcile pass failed and the last failure.
	done func(failures int64, last string)
}

// warnCounter counts the warnings a reconcile pass logs: every failed step logs one.
type warnCounter struct {
	schemas.Logger
	n    atomic.Int64
	last atomic.Value // string
}

func (w *warnCounter) Warn(msg string, args ...any) {
	w.n.Add(1)
	w.last.Store(fmt.Sprintf(msg, args...))
	w.Logger.Warn(msg, args...)
}

// NewReconciler returns a reconciler for s. Run starts it.
func NewReconciler(s *server.BifrostHTTPServer, logger schemas.Logger) *Reconciler {
	return &Reconciler{s: s, logger: &warnCounter{Logger: logger}, trigger: make(chan configEvent, 1024)}
}

// Notify queues a reconcile for a write a peer made. It never blocks.
func (r *Reconciler) Notify(e configEvent) {
	select {
	case r.trigger <- e:
	default:
	}
}

// Run reconciles after peer writes (debounced) and every interval, until ctx ends.
func (r *Reconciler) Run(ctx context.Context, interval time.Duration) {
	st := &settings{}
	r.syncSettings(ctx, st) // record the boot baseline; nothing to apply yet
	tick := time.NewTicker(interval)
	defer tick.Stop()
	const debounce = 250 * time.Millisecond
	var pending []configEvent
	var timer <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-r.trigger:
			pending = append(pending, e)
			if timer == nil {
				timer = time.After(debounce)
			}
		case <-timer:
			r.reconcile(ctx, st, pending)
			pending, timer = nil, nil
		case <-tick.C:
			r.reconcile(ctx, st, nil)
		}
	}
}

func (r *Reconciler) reconcile(ctx context.Context, st *settings, events []configEvent) {
	start := r.logger.n.Load()
	defer func() {
		if r.done != nil {
			last, _ := r.logger.last.Load().(string)
			r.done(r.logger.n.Load()-start, last)
		}
	}()
	s := r.s
	live := s.Config.LiveStore
	before := takeSnapshot(live)
	for _, kind := range refreshedKinds {
		if err := live.RefreshKind(ctx, kind); err != nil {
			r.logger.Warn("[cluster] refresh %s: %v", kind, err)
		}
	}
	after := takeSnapshot(live)

	r.applyProviders(ctx, before.providers, after.providers)
	r.applyMCPClients(ctx, before.mcp, after.mcp)
	r.applyAgents(ctx, before.agents, after.agents)
	r.syncSettings(ctx, st)
	r.applyPathExtras(ctx, events)
}

func (r *Reconciler) applyProviders(ctx context.Context, before, after map[schemas.ModelProvider]fingerprint) {
	s := r.s
	for p, h := range after {
		old, existed := before[p]
		if existed && old == h {
			continue
		}
		if err := s.Client.UpdateProvider(p); err != nil {
			r.logger.Warn("[cluster] rebuild provider %s: %v", p, err)
		}
		if _, err := s.ReloadProvider(ctx, p, !existed); err != nil {
			r.logger.Warn("[cluster] reload provider %s: %v", p, err)
		}
		r.logger.Info("[cluster] applied provider %s from a peer", p)
	}
	for p := range before {
		if _, ok := after[p]; ok {
			continue
		}
		if err := s.Client.RemoveProvider(p); err != nil && !strings.Contains(err.Error(), "not found") {
			r.logger.Warn("[cluster] remove provider %s: %v", p, err)
		}
		if s.Config.ModelCatalog != nil {
			s.Config.ModelCatalog.InvalidateLiveProvider(p)
			s.Config.ModelCatalog.RemoveKeyConfigForProvider(p)
		}
		r.logger.Info("[cluster] removed provider %s as a peer did", p)
	}
}

func (r *Reconciler) applyMCPClients(ctx context.Context, before, after map[string]fingerprint) {
	s := r.s
	changed := false
	for id, h := range after {
		old, existed := before[id]
		switch {
		case !existed:
			if err := s.AddMCPClient(ctx, &schemas.MCPClientConfig{ID: id}); err != nil {
				r.logger.Warn("[cluster] add MCP client %s: %v", id, err)
			}
		case old != h:
			if err := s.UpdateMCPClient(ctx, id, nil); err != nil {
				r.logger.Warn("[cluster] update MCP client %s: %v", id, err)
			}
		default:
			continue
		}
		changed = true
	}
	for id := range before {
		if _, ok := after[id]; !ok {
			if err := s.RemoveMCPClient(ctx, id); err != nil {
				r.logger.Warn("[cluster] remove MCP client %s: %v", id, err)
			}
			changed = true
		}
	}
	if changed {
		// Credentials may have rotated with the change; per-user caches are cheap to refill.
		s.FlushOauthTokenCache(ctx)
		s.FlushMCPHeaderCredentialCache(ctx)
	}
}

func (r *Reconciler) applyAgents(ctx context.Context, before, after map[string]fingerprint) {
	h := r.s.AgentGatewayHandler
	if h == nil {
		return
	}
	for name, fp := range after {
		if old, ok := before[name]; ok && old == fp {
			continue
		}
		if err := h.ReloadRegistration(ctx, name); err != nil {
			r.logger.Warn("[cluster] reload agent %s: %v", name, err)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			h.RemoveRegistration(name)
		}
	}
}

// syncSettings applies the settings stored outside the live store when they changed since the
// last pass. The first pass only records them: boot already applied them.
func (r *Reconciler) syncSettings(ctx context.Context, st *settings) {
	s := r.s
	cs := s.Config.ConfigStore
	apply := st.initialized

	// Auth config is cheap and security relevant: always take the stored one.
	if ac, err := cs.GetAuthConfig(ctx); err == nil && s.AuthMiddleware != nil {
		s.AuthMiddleware.UpdateAuthConfig(ac)
		if ac != nil {
			s.AuthMiddleware.ClearBootstrapToken()
		}
	}

	if cc, err := cs.GetClientConfig(ctx); err == nil && cc != nil {
		if fp := hashOf(cc); fp != st.client {
			st.client = fp
			if apply {
				if err := s.ReloadClientConfigFromConfigStore(ctx); err != nil {
					r.logger.Warn("[cluster] reload client config: %v", err)
				}
				if err := s.ReloadHeaderFilterConfig(ctx, cc.HeaderFilterConfig); err != nil {
					r.logger.Warn("[cluster] reload header filter: %v", err)
				}
				r.logger.Info("[cluster] applied client config from a peer")
			}
		}
	}

	if pc, err := cs.GetProxyConfig(ctx); err == nil {
		if fp := hashOf(pc); fp != st.proxy {
			st.proxy = fp
			if apply && pc != nil {
				if err := s.ReloadProxyConfig(ctx, pc); err != nil {
					r.logger.Warn("[cluster] reload proxy config: %v", err)
				}
			}
		}
	}

	if cx, err := cs.GetComplexityAnalyzerConfig(ctx); err == nil {
		if fp := hashOf(cx); fp != st.complexity {
			st.complexity = fp
			if apply && cx != nil {
				if err := s.ReloadComplexityAnalyzerConfig(ctx, cx); err != nil {
					r.logger.Warn("[cluster] reload complexity analyzer: %v", err)
				}
			}
		}
	}

	if fc, err := cs.GetFrameworkConfig(ctx); err == nil {
		if fp := hashOf(fc); fp != st.framework {
			st.framework = fp
			if apply {
				// Pricing data is shared through the database: load it, never re-sync from the URL.
				if err := s.ReloadPricingFromDBAndPopulateModelPool(ctx); err != nil {
					r.logger.Warn("[cluster] reload pricing: %v", err)
				}
			}
		}
	}

	r.syncPlugins(ctx, st, apply)
	st.initialized = true
}

func (r *Reconciler) syncPlugins(ctx context.Context, st *settings, apply bool) {
	s := r.s
	rows, err := s.Config.ConfigStore.GetPlugins(ctx)
	if err != nil {
		r.logger.Warn("[cluster] list plugins: %v", err)
		return
	}
	next := make(map[string]fingerprint, len(rows))
	for _, row := range rows {
		fp := hashOf([]any{row.Enabled, row.Path, row.ConfigJSON, row.Placement, row.Order, row.UpdatedAt})
		next[row.Name] = fp
		if !apply || st.plugins[row.Name] == fp {
			continue
		}
		if row.Enabled {
			if err := s.ReloadPlugin(ctx, row.Name, row.Path, row.Config, row.Placement, row.Order); err != nil {
				r.logger.Warn("[cluster] reload plugin %s: %v", row.Name, err)
			}
		} else if err := s.RemovePlugin(context.WithValue(ctx, handlers.PluginDisabledKey, true), row.Name); err != nil {
			r.logger.Warn("[cluster] disable plugin %s: %v", row.Name, err)
		}
	}
	if apply {
		for name := range st.plugins {
			if _, ok := next[name]; !ok {
				if err := s.RemovePlugin(ctx, name); err != nil {
					r.logger.Warn("[cluster] remove plugin %s: %v", name, err)
				}
			}
		}
	}
	st.plugins = next
}

// applyPathExtras handles writes whose effect is not visible in the live store or the settings.
func (r *Reconciler) applyPathExtras(ctx context.Context, events []configEvent) {
	s := r.s
	relays, pricing := false, false
	for _, e := range events {
		switch {
		case strings.HasPrefix(e.Path, "/api/relays"):
			relays = true
		case strings.Contains(e.Path, "pricing") || strings.HasPrefix(e.Path, "/api/datasheet"):
			pricing = true
		}
	}
	if relays && s.RelaysHandler != nil {
		if err := s.RelaysHandler.ReloadFromStore(ctx); err != nil {
			r.logger.Warn("[cluster] reload relays: %v", err)
		}
	}
	if pricing {
		if err := s.ReloadPricingFromDBAndPopulateModelPool(ctx); err != nil {
			r.logger.Warn("[cluster] reload pricing: %v", err)
		}
	}
}

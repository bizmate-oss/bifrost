package cluster

import (
	"context"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/valyala/fasthttp"
)

// Start joins this node to the cluster and returns the wrapper that announces this node's writes.
// It needs a Postgres config store shared by every node; with clustering not configured it returns
// nil and does nothing.
func Start(ctx context.Context, s *server.BifrostHTTPServer, o Options, logger schemas.Logger) (func(fasthttp.RequestHandler) fasthttp.RequestHandler, error) {
	if !o.Enabled() {
		return nil, nil
	}
	if name := s.Config.ConfigStore.DB().Dialector.Name(); name != "postgres" {
		return nil, fmt.Errorf("clustering needs a postgres config store shared by every node, this node uses %s", name)
	}
	bus, err := NewBus(ctx, o, logger)
	if err != nil {
		return nil, err
	}
	reconciler := NewReconciler(s, logger)
	go reconciler.Run(ctx, o.ReconcileEvery)

	var usage *UsageExchange
	if gp, err := lib.FindPluginAs[*governance.GovernancePlugin](s.Config, governance.PluginName); err == nil && gp != nil {
		if store, ok := gp.GetGovernanceStore().(UsageStore); ok {
			usage = NewUsageExchange(store, bus, logger)
			go usage.Run(ctx, o.UsageEvery)
		}
	}
	if usage == nil {
		logger.Warn("[cluster] governance store not found: budgets and rate limits are counted per node")
	}

	bus.Subscribe(ctx, func(e envelope) {
		if e.Config != nil {
			reconciler.Notify(*e.Config)
		}
		if e.Usage != nil && usage != nil {
			usage.Receive(e.Usage)
		}
	})
	go func() {
		<-ctx.Done()
		_ = bus.Close()
	}()

	// Only the leader downloads the pricing datasheet; after it writes the result, peers reload it
	// from the database (the reconciler reloads pricing for any /api/datasheet event).
	if mc := s.Config.ModelCatalog; mc != nil {
		leader, err := NewLeader(s.Config.ConfigStore, logger)
		if err != nil {
			return nil, err
		}
		go leader.Run(ctx, leaderRenew)
		mc.SetShouldSyncGate(leader.IsLeader)
		mc.SetAfterSyncHook(func(ctx context.Context) {
			bus.Publish(ctx, envelope{Config: &configEvent{Method: "SYNC", Path: "/api/datasheet/sync"}})
		})
	}

	observer := NewWriteObserver(ctx, bus)
	logger.Info("[cluster] joined as node %s (reconcile every %s, usage every %s)", bus.Node(), o.ReconcileEvery, o.UsageEvery)
	return observer.Wrap, nil
}

package cluster

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/valyala/fasthttp"
)

// Start joins this node to the cluster and returns the wrapper that announces this node's writes
// and the node's status. It needs a Postgres config store shared by every node; with clustering
// not configured it returns nils and does nothing.
func Start(ctx context.Context, s *server.BifrostHTTPServer, o Options, logger schemas.Logger) (func(fasthttp.RequestHandler) fasthttp.RequestHandler, *Status, error) {
	if !o.Enabled() {
		return nil, nil, nil
	}
	if name := s.Config.ConfigStore.DB().Dialector.Name(); name != "postgres" {
		return nil, nil, fmt.Errorf("clustering needs a postgres config store shared by every node, this node uses %s", name)
	}
	bus, err := NewBus(ctx, o, logger)
	if err != nil {
		return nil, nil, err
	}
	incidents := NewIncidents(bus.client, o.Prefix, bus.Node())
	go incidents.Run(ctx)
	bus.published = func(err error) {
		incidents.Condition("publish", err != nil, Incident{Code: CodePublishFailed, Category: CategoryDelivery, Severity: "warning", Message: errText(err)})
	}
	reconciler := NewReconciler(s, logger)
	reconciler.done = func(failures int64, last string) {
		incidents.Condition("reconcile", failures > 0, Incident{Code: CodeReconcileFailed, Category: CategoryDelivery, Severity: "warning",
			Params: map[string]string{"count": strconv.FormatInt(failures, 10)}, Message: last})
	}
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
	var isLeader func(context.Context) bool
	if mc := s.Config.ModelCatalog; mc != nil {
		leader, err := NewLeader(s.Config.ConfigStore, logger)
		if err != nil {
			return nil, nil, err
		}
		isLeader = leader.IsLeader
		go leader.Run(ctx, leaderRenew)
		mc.SetShouldSyncGate(leader.IsLeader)
		mc.SetAfterSyncHook(func(ctx context.Context) {
			bus.Publish(ctx, envelope{Config: &configEvent{Method: "SYNC", Path: "/api/datasheet/sync"}})
		})
	}

	observer := NewWriteObserver(ctx, bus)
	status := &Status{bus: bus, prefix: o.Prefix, version: s.Version, started: time.Now().UTC(), leader: isLeader, requests: observer.requests.Load, live: s.Config.LiveStore, opts: o,
		incidents: incidents, probes: storeProbes(s.Config.ConfigStore, s.Config.LogsStore)}
	go status.Run(ctx)
	logger.Info("[cluster] joined as node %s (reconcile every %s, usage every %s)", bus.Node(), o.ReconcileEvery, o.UsageEvery)
	return observer.Wrap, status, nil
}

// storeProbes pings the config store and, when there is one, the logs store.
func storeProbes(cs configstore.ConfigStore, ls logstore.LogStore) []storeProbe {
	probes := []storeProbe{{kind: "config_store", ping: func(ctx context.Context) error {
		sqlDB, err := cs.DB().DB()
		if err != nil {
			return err
		}
		return sqlDB.PingContext(ctx)
	}}}
	if ls != nil {
		probes = append(probes, storeProbe{kind: "logs_store", ping: ls.Ping})
	}
	return probes
}

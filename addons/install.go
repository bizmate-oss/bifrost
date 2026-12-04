// Package addons extends an OSS Bifrost server, without changing upstream code, with scoped
// management API keys and (optionally) multi-node clustering. Install runs between
// BifrostHTTPServer.Bootstrap and Start.
package addons

import (
	"context"
	"fmt"

	"github.com/maximhq/bifrost/addons/apikeys"
	"github.com/maximhq/bifrost/addons/cluster"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/valyala/fasthttp"
)

// Install wires the add-ons into a bootstrapped server and rebuilds its root handler with the
// add-on wrappers placed right in front of the router.
func Install(ctx context.Context, s *server.BifrostHTTPServer, logger schemas.Logger) error {
	if s.Config == nil || s.Config.ConfigStore == nil || s.AuthMiddleware == nil || s.Router == nil || s.Server == nil {
		logger.Warn("[addons] no config store or auth middleware: API keys and clustering are disabled")
		return nil
	}
	db := s.Config.ConfigStore.DB()
	if err := apikeys.Migrate(ctx, db, logger); err != nil {
		return fmt.Errorf("api keys migration: %w", err)
	}
	keyStore := apikeys.NewStore(db)
	apikeys.NewHandler(keyStore).RegisterRoutes(s.Router,
		handlers.RequireConfigStoreMiddleware(s.Config.ConfigStore),
		s.AuthMiddleware.SetupLockMiddleware(),
		s.AuthMiddleware.APIMiddleware(),
	)

	var inner fasthttp.RequestHandler = s.Router.Handler
	opts, err := cluster.FromEnv()
	if err != nil {
		return err
	}
	announce, status, err := cluster.Start(ctx, s, opts, logger)
	if err != nil {
		return fmt.Errorf("cluster: %w", err)
	}
	cluster.NewStatusHandler(status, s.Config).RegisterRoutes(s.Router,
		handlers.RequireConfigStoreMiddleware(s.Config.ConfigStore),
		s.AuthMiddleware.SetupLockMiddleware(),
		s.AuthMiddleware.APIMiddleware(),
	)
	if announce != nil {
		inner = announce(inner)
	}
	inner = apikeys.Wrap(keyStore, s.Config.ConfigStore, s.AuthMiddleware, inner)
	s.Server.Handler = handlers.ServerRootHandler(s.CORSMiddleware, s.Config, inner)
	logger.Info("[addons] scoped API keys enabled")
	return nil
}

package apikeys

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/valyala/fasthttp"
)

// Auth is the part of the upstream auth middleware the add-on needs.
type Auth interface {
	IsDashboardAuthActive() bool
}

// Wrap returns next guarded by API key authentication. It runs inside the server's root chain
// (after base-path stripping and body decoding) and before the router, so the path it scopes
// is the raw path the router dispatches on. Requests without a "bfk_" bearer token, or outside
// /api/, pass through untouched to upstream auth.
func Wrap(store *Store, configStore configstore.ConfigStore, auth Auth, next fasthttp.RequestHandler) fasthttp.RequestHandler {
	return func(ctx *fasthttp.RequestCtx) {
		token, ok := bearerKey(ctx)
		path := string(ctx.Request.URI().PathOriginal())
		if !ok || !strings.HasPrefix(path, "/api/") || !auth.IsDashboardAuthActive() {
			next(ctx)
			return
		}
		key, err := store.ByHash(ctx, encrypt.HashSHA256(token))
		if err != nil {
			handlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to verify api key")
			return
		}
		if key == nil || (key.ExpiresAt != nil && !time.Now().Before(*key.ExpiresAt)) {
			handlers.SendError(ctx, fasthttp.StatusUnauthorized, "Unauthorized")
			return
		}
		method := string(ctx.Method())
		if !Allows(key.Permissions, method, path) {
			handlers.SendError(ctx, fasthttp.StatusForbidden, fmt.Sprintf("api key %q does not grant %s on %s", key.Name, method, resourceOf(path)))
			return
		}
		if method == fasthttp.MethodPut && path == "/api/config" && changesAuthConfig(ctx, configStore, ctx.PostBody()) {
			handlers.SendError(ctx, fasthttp.StatusForbidden, "api keys cannot change auth_config")
			return
		}
		ctx.SetUserValue(ContextKeyAPIKeyID, key.ID)
		ctx.SetUserValue(schemas.IsAPIKeyAuthContextKey, true)
		ctx.SetUserValue(schemas.IsLocalAdminContextKey, true)
		next(ctx)
	}
}

func bearerKey(ctx *fasthttp.RequestCtx) (string, bool) {
	auth := string(ctx.Request.Header.Peek("Authorization"))
	scheme, token, ok := strings.Cut(auth, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, strings.HasPrefix(token, KeyPrefix)
}

// changesAuthConfig reports whether a PUT /api/config body would switch dashboard auth or
// replace the admin credentials. Echoing auth_config back unchanged is allowed. It fails
// closed: an unreadable body or stored config counts as a change.
func changesAuthConfig(ctx context.Context, store configstore.ConfigStore, body []byte) bool {
	var payload struct {
		AuthConfig *struct {
			IsEnabled     bool               `json:"is_enabled"`
			AdminUserName *schemas.SecretVar `json:"admin_username"`
			AdminPassword *schemas.SecretVar `json:"admin_password"`
		} `json:"auth_config"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return true
	}
	a := payload.AuthConfig
	if a == nil {
		return false
	}
	stored, err := store.GetAuthConfig(ctx)
	if err != nil || stored == nil {
		return true
	}
	return a.IsEnabled != stored.IsEnabled ||
		(a.AdminUserName != nil && !a.AdminUserName.Equals(stored.AdminUserName)) ||
		(a.AdminPassword != nil && !a.AdminPassword.ShouldPreserveStored())
}

// Handler serves the API key management routes. Only an admin reaches them: Wrap refuses
// every key on the api-keys resource, and the handlers refuse key callers again.
type Handler struct{ store *Store }

// NewHandler returns a Handler over store.
func NewHandler(store *Store) *Handler { return &Handler{store: store} }

// RegisterRoutes registers the routes behind the given (admin auth) middlewares.
func (h *Handler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	r.GET("/api/api-keys", lib.ChainMiddlewares(h.list, middlewares...))
	r.POST("/api/api-keys", lib.ChainMiddlewares(h.create, middlewares...))
	r.DELETE("/api/api-keys/{id}", lib.ChainMiddlewares(h.delete, middlewares...))
}

func refuseKeyCaller(ctx *fasthttp.RequestCtx) bool {
	if id, _ := ctx.UserValue(ContextKeyAPIKeyID).(string); id != "" {
		handlers.SendError(ctx, fasthttp.StatusForbidden, "api keys cannot manage api keys")
		return true
	}
	return false
}

func (h *Handler) list(ctx *fasthttp.RequestCtx) {
	if refuseKeyCaller(ctx) {
		return
	}
	keys, err := h.store.List(ctx)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to list api keys: %v", err))
		return
	}
	handlers.SendJSON(ctx, map[string]any{"api_keys": keys})
}

func (h *Handler) create(ctx *fasthttp.RequestCtx) {
	if refuseKeyCaller(ctx) {
		return
	}
	var req struct {
		Name        string   `json:"name"`
		Permissions []string `json:"permissions"`
		ExpiresAt   string   `json:"expires_at,omitempty"`
	}
	if err := json.Unmarshal(ctx.PostBody(), &req); err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "name is required")
		return
	}
	perms, err := ValidatePermissions(req.Permissions)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	expiresAt, err := ParseExpiry(req.ExpiresAt)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "expires_at must be in the future")
		return
	}
	key, plaintext, err := h.store.Create(ctx, name, perms, expiresAt)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to create api key: %v", err))
		return
	}
	lib.RecordAuditChange(ctx, "api_key.created", "api_key", key.ID, key.Name, nil, key)
	handlers.SendJSONWithStatus(ctx, map[string]any{"api_key": key, "key": plaintext}, fasthttp.StatusCreated)
}

func (h *Handler) delete(ctx *fasthttp.RequestCtx) {
	if refuseKeyCaller(ctx) {
		return
	}
	id, _ := ctx.UserValue("id").(string)
	deleted, err := h.store.Delete(ctx, id)
	if err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to delete api key: %v", err))
		return
	}
	if !deleted {
		handlers.SendError(ctx, fasthttp.StatusNotFound, "api key not found")
		return
	}
	lib.RecordAuditChange(ctx, "api_key.deleted", "api_key", id, "", nil, nil)
	handlers.SendJSON(ctx, map[string]any{"message": "api key deleted"})
}

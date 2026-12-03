package apikeys

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

func TestAllows(t *testing.T) {
	cases := []struct {
		perms  []string
		method string
		path   string
		want   bool
	}{
		{[]string{"providers:read"}, "GET", "/api/providers/openai", true},
		{[]string{"providers:read"}, "PUT", "/api/providers/openai", false},
		{[]string{"providers:write"}, "PUT", "/api/providers/openai", true},
		{[]string{"providers:write"}, "GET", "/api/providers", true},
		{[]string{"providers"}, "DELETE", "/api/providers/openai", true},
		{[]string{"providers:write"}, "GET", "/api/logs", false},
		{[]string{"*:read"}, "GET", "/api/logs", true},
		{[]string{"*:read"}, "POST", "/api/logs", false},
		{[]string{"*"}, "POST", "/api/governance/virtual-keys", true},
		{[]string{"*"}, "GET", "/api/api-keys", false},
		{[]string{"*"}, "GET", "/v1/chat/completions", false},
		{nil, "GET", "/api/providers", false},
	}
	for _, c := range cases {
		require.Equal(t, c.want, Allows(c.perms, c.method, c.path), "%v %s %s", c.perms, c.method, c.path)
	}
}

func TestValidatePermissions(t *testing.T) {
	got, err := ValidatePermissions([]string{" Providers:READ ", "providers:read", "*:write", "logs"})
	require.NoError(t, err)
	require.Equal(t, []string{"providers:read", "*:write", "logs"}, got)
	for _, bad := range [][]string{nil, {""}, {"providers:admin"}, {"a/b"}, {"api-keys:read"}, {"api-keys"}} {
		_, err := ValidatePermissions(bad)
		require.Error(t, err, "%v", bad)
	}
}

func TestParseExpiry(t *testing.T) {
	for _, empty := range []string{"", "  "} {
		got, err := ParseExpiry(empty)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	got, err := ParseExpiry("2999-01-31")
	require.NoError(t, err)
	require.Equal(t, time.Date(2999, 1, 31, 23, 59, 59, 0, time.UTC), *got)
	got, err = ParseExpiry("2999-01-31T10:00:00Z")
	require.NoError(t, err)
	require.Equal(t, 10, got.Hour())
	_, err = ParseExpiry("tomorrow")
	require.Error(t, err)
}

type fixture struct {
	store    *Store
	cs       configstore.ConfigStore
	auth     *handlers.AuthMiddleware
	handler  *Handler
	stored   string
	upstream fasthttp.RequestHandler
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	logger := bifrost.NewDefaultLogger(schemas.LogLevelError)
	handlers.SetLogger(logger)
	cs, err := configstore.NewConfigStore(context.Background(), &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, logger)
	require.NoError(t, err)
	require.NoError(t, Migrate(context.Background(), cs.DB(), logger))
	const pass = "Current-Pass-1234!"
	hash, err := encrypt.Hash(pass)
	require.NoError(t, err)
	authConfig := &configstore.AuthConfig{AdminUserName: schemas.NewSecretVar("admin"), AdminPassword: schemas.NewSecretVar(hash), IsEnabled: true}
	require.NoError(t, cs.UpdateAuthConfig(context.Background(), authConfig))
	auth, err := handlers.InitAuthMiddleware(cs, nil, nil, "")
	require.NoError(t, err)
	f := &fixture{store: NewStore(cs.DB()), cs: cs, auth: auth, stored: pass}
	f.handler = NewHandler(f.store)
	// The upstream /api chain behind the add-on wrapper: setup lock, then admin auth.
	f.upstream = auth.SetupLockMiddleware()(auth.APIMiddleware()(func(ctx *fasthttp.RequestCtx) {
		ctx.SetStatusCode(fasthttp.StatusOK)
	}))
	return f
}

func reqCtx(method, path, bearer, body string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.Header.SetMethod(method)
	req.SetRequestURI(path)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.SetBodyString(body)
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, nil, nil)
	return ctx
}

func (f *fixture) do(method, path, bearer, body string) int {
	ctx := reqCtx(method, path, bearer, body)
	Wrap(f.store, f.cs, f.auth, f.upstream)(ctx)
	return ctx.Response.StatusCode()
}

func (f *fixture) create(t *testing.T, body string) string {
	t.Helper()
	ctx := reqCtx("POST", "/api/api-keys", "", body)
	f.handler.create(ctx)
	require.Equal(t, fasthttp.StatusCreated, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var resp struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &resp))
	require.Regexp(t, `^bfk_[0-9a-f]{64}$`, resp.Key)
	return resp.Key
}

func TestWrapThroughUpstreamAuth(t *testing.T) {
	f := newFixture(t)
	key := f.create(t, `{"name":"ci","permissions":["providers:read","logs:write"]}`)

	require.Equal(t, fasthttp.StatusOK, f.do("GET", "/api/providers", key, ""))
	require.Equal(t, fasthttp.StatusOK, f.do("POST", "/api/logs/search", key, ""))
	require.Equal(t, fasthttp.StatusForbidden, f.do("PUT", "/api/providers/openai", key, ""))
	require.Equal(t, fasthttp.StatusForbidden, f.do("GET", "/api/governance/virtual-keys", key, ""))
	require.Equal(t, fasthttp.StatusUnauthorized, f.do("GET", "/api/providers", "bfk_unknown", ""))
	require.Equal(t, fasthttp.StatusUnauthorized, f.do("GET", "/api/providers", "", ""), "no credential still needs upstream auth")

	full := f.create(t, `{"name":"full","permissions":["*"]}`)
	require.Equal(t, fasthttp.StatusForbidden, f.do("GET", "/api/api-keys", full, ""))

	// Expired keys stop working.
	soon := f.create(t, `{"name":"soon","permissions":["*"],"expires_at":"`+time.Now().Add(time.Second).Format(time.RFC3339Nano)+`"}`)
	require.Equal(t, fasthttp.StatusOK, f.do("GET", "/api/providers", soon, ""))
	time.Sleep(1100 * time.Millisecond)
	require.Equal(t, fasthttp.StatusUnauthorized, f.do("GET", "/api/providers", soon, ""))

	// Deleted keys stop working.
	keys, err := f.store.List(context.Background())
	require.NoError(t, err)
	for _, k := range keys {
		ctx := reqCtx("DELETE", "/api/api-keys/"+k.ID, "", "")
		ctx.SetUserValue("id", k.ID)
		f.handler.delete(ctx)
		require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	}
	require.Equal(t, fasthttp.StatusUnauthorized, f.do("GET", "/api/providers", key, ""))

	// The handlers refuse key callers directly too.
	ctx := reqCtx("GET", "/api/api-keys", "", "")
	ctx.SetUserValue(ContextKeyAPIKeyID, "some-id")
	f.handler.list(ctx)
	require.Equal(t, fasthttp.StatusForbidden, ctx.Response.StatusCode())
}

func TestWrapRefusesAuthConfigChanges(t *testing.T) {
	f := newFixture(t)
	key := f.create(t, `{"name":"cfg","permissions":["config:write"]}`)
	for body, want := range map[string]int{
		`{"auth_config":{"is_enabled":true,"admin_username":"admin","admin_password":"New-Pass-5678!"}}`: fasthttp.StatusForbidden,
		`{"auth_config":{"is_enabled":true,"admin_username":"intruder"}}`:                                fasthttp.StatusForbidden,
		`{"auth_config":{"is_enabled":false}}`:                                                           fasthttp.StatusForbidden,
		`not json`:                                                                                       fasthttp.StatusForbidden,
		`{"auth_config":{"is_enabled":true,"admin_username":"admin"}}`:                                   fasthttp.StatusOK,
		`{"client_config":{"log_retention_days":7}}`:                                                     fasthttp.StatusOK,
	} {
		require.Equal(t, want, f.do("PUT", "/api/config", key, body), body)
	}
}

func TestWrapIgnoredWhileDashboardAuthIsOff(t *testing.T) {
	f := newFixture(t)
	key := f.create(t, `{"name":"x","permissions":["*"]}`)
	f.auth.UpdateAuthConfig(&configstore.AuthConfig{IsEnabled: false})
	ctx := reqCtx("GET", "/api/providers", key, "")
	Wrap(f.store, f.cs, f.auth, func(ctx *fasthttp.RequestCtx) {
		_, marked := ctx.UserValue(schemas.IsAPIKeyAuthContextKey).(bool)
		require.False(t, marked, "keys must not bypass the setup lock while dashboard auth is off")
	})(ctx)
}

func TestCreateValidation(t *testing.T) {
	f := newFixture(t)
	for _, body := range []string{
		`{"permissions":["*"]}`,
		`{"name":"x","permissions":[]}`,
		`{"name":"x","permissions":["api-keys:write"]}`,
		`{"name":"x","permissions":["*"],"expires_at":"2000-01-01"}`,
		`{"name":"x","permissions":["*"],"expires_at":"soon"}`,
		`not json`,
	} {
		ctx := reqCtx("POST", "/api/api-keys", "", body)
		f.handler.create(ctx)
		require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), body)
	}
	for _, body := range []string{
		`{"name":"a","permissions":["*"],"expires_at":""}`,
		`{"name":"b","permissions":["*"],"expires_at":null}`,
		`{"name":"c","permissions":["*"]}`,
	} {
		f.create(t, body)
	}
}

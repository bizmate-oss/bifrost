// Package apikeys adds scoped management API keys to an OSS Bifrost server without changing
// upstream code. A key ("bfk_<hex>", sent as "Authorization: Bearer bfk_...") is checked by a
// wrapper around the router; a valid key with the right scope marks the request with
// schemas.IsAPIKeyAuthContextKey, which the upstream auth middlewares already honour.
package apikeys

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

// KeyPrefix marks a scoped management API key.
const KeyPrefix = "bfk_"

// selfResource is the management resource for API keys. No key can reach it, so a key
// cannot mint a broader one.
const selfResource = "api-keys"

type ctxKey string

// ContextKeyAPIKeyID carries the ID of the key that authenticated the request.
const ContextKeyAPIKeyID ctxKey = "addon-api-key-id"

// Key is a stored API key. Only the SHA-256 hash of the secret is kept.
type Key struct {
	ID          string     `gorm:"primaryKey;type:varchar(255)" json:"id"`
	Name        string     `gorm:"type:varchar(255);not null" json:"name"`
	KeyHash     string     `gorm:"type:varchar(64);not null;uniqueIndex:idx_addon_api_key_hash" json:"-"`
	KeyPrefix   string     `gorm:"type:varchar(32)" json:"key_prefix"`
	Permissions []string   `gorm:"serializer:json;type:text" json:"permissions"`
	ExpiresAt   *time.Time `gorm:"index" json:"expires_at,omitempty"`
	CreatedAt   time.Time  `gorm:"not null" json:"created_at"`
	UpdatedAt   time.Time  `gorm:"not null" json:"updated_at"`
}

// TableName keeps the add-on's table apart from any upstream table.
func (Key) TableName() string { return "addon_api_keys" }

// Migrate creates the add-on's table through the config store's migration runner.
func Migrate(ctx context.Context, db *gorm.DB, logger schemas.Logger) error {
	return configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: "addon_api_keys_table",
		Migrate: func(tx *gorm.DB) error {
			if tx.Migrator().HasTable(&Key{}) {
				return nil
			}
			return tx.WithContext(ctx).Migrator().CreateTable(&Key{})
		},
		Rollback: func(tx *gorm.DB) error { return tx.WithContext(ctx).Migrator().DropTable(&Key{}) },
	})
}

var permissionPattern = regexp.MustCompile(`^(\*|[a-z0-9][a-z0-9-]*)(:(read|write))?$`)

// resourceOf returns the management resource of a path: the first segment after "/api/".
func resourceOf(path string) string {
	rest, ok := strings.CutPrefix(path, "/api/")
	if !ok {
		return ""
	}
	resource, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(resource)
}

// Allows reports whether permissions grant method on path. A permission is
// "<resource>:<read|write>", "<resource>" (both), with "*" matching every resource. GET, HEAD
// and OPTIONS need read; any other method needs write, which also grants read.
func Allows(permissions []string, method, path string) bool {
	resource := resourceOf(path)
	if resource == "" || resource == selfResource {
		return false
	}
	needWrite := method != fasthttp.MethodGet && method != fasthttp.MethodHead && method != fasthttp.MethodOptions
	for _, p := range permissions {
		res, access, hasAccess := strings.Cut(p, ":")
		if res != "*" && res != resource {
			continue
		}
		if !hasAccess || access == "write" || !needWrite {
			return true
		}
	}
	return false
}

// ValidatePermissions normalizes permissions and rejects malformed ones and grants on api-keys.
func ValidatePermissions(permissions []string) ([]string, error) {
	if len(permissions) == 0 {
		return nil, errors.New("at least one permission is required")
	}
	out := make([]string, 0, len(permissions))
	for _, p := range permissions {
		p = strings.ToLower(strings.TrimSpace(p))
		if !permissionPattern.MatchString(p) {
			return nil, fmt.Errorf("invalid permission %q: use <resource>:<read|write>, <resource>, or * as the resource", p)
		}
		if res, _, _ := strings.Cut(p, ":"); res == selfResource {
			return nil, fmt.Errorf("api keys cannot be granted access to %s", selfResource)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// ParseExpiry parses an optional expiry: empty (never), RFC 3339, or YYYY-MM-DD (end of that
// day, UTC).
func ParseExpiry(value string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return &t, nil
	}
	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return nil, errors.New("expires_at must be empty, an RFC 3339 time, or a YYYY-MM-DD date")
	}
	end := day.Add(24*time.Hour - time.Second)
	return &end, nil
}

// Store reads and writes keys in the config store database.
type Store struct{ db *gorm.DB }

// NewStore returns a Store over db.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// List returns every key, newest first.
func (s *Store) List(ctx context.Context) ([]Key, error) {
	keys := []Key{}
	err := s.db.WithContext(ctx).Order("created_at DESC").Find(&keys).Error
	return keys, err
}

// ByHash returns the key whose secret hashes to hash, or nil.
func (s *Store) ByHash(ctx context.Context, hash string) (*Key, error) {
	var k Key
	if err := s.db.WithContext(ctx).First(&k, "key_hash = ?", hash).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &k, nil
}

// Create stores a new key and returns it with its one-time plaintext secret.
func (s *Store) Create(ctx context.Context, name string, permissions []string, expiresAt *time.Time) (*Key, string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, "", err
	}
	plaintext := KeyPrefix + hex.EncodeToString(secret)
	k := &Key{
		ID:          uuid.NewString(),
		Name:        name,
		KeyHash:     encrypt.HashSHA256(plaintext),
		KeyPrefix:   plaintext[:len(KeyPrefix)+8],
		Permissions: permissions,
		ExpiresAt:   expiresAt,
	}
	if err := s.db.WithContext(ctx).Create(k).Error; err != nil {
		return nil, "", err
	}
	return k, plaintext, nil
}

// Delete removes a key and reports whether it existed.
func (s *Store) Delete(ctx context.Context, id string) (bool, error) {
	res := s.db.WithContext(ctx).Delete(&Key{}, "id = ?", id)
	return res.RowsAffected > 0, res.Error
}

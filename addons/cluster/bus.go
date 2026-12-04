// Package cluster lets several OSS Bifrost nodes that share one Postgres config store act as one
// gateway. Nodes exchange two kinds of messages over Redis pub/sub:
//
//   - config: a node handled a management write; every other node reconciles its in-memory state
//     (live store, provider clients, MCP connections, plugins, settings) against the database.
//   - usage: each node's budget and rate-limit usage since its last report, so limits hold across
//     the cluster instead of per node.
//
// Redis carries notifications only. The database stays the source of truth, and a periodic
// reconcile repairs any node that missed a message.
package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/redis/go-redis/v9"
)

// Options configures the cluster. FromEnv reads it from the environment.
type Options struct {
	RedisURL       string        // BIFROST_CLUSTER_REDIS_URL, e.g. redis://:password@redis:6379/0; empty disables clustering
	Prefix         string        // BIFROST_CLUSTER_CHANNEL_PREFIX, default "bifrost:cluster"
	ReconcileEvery time.Duration // BIFROST_CLUSTER_RECONCILE_INTERVAL, default 60s: the safety-net full reconcile
	UsageEvery     time.Duration // BIFROST_CLUSTER_USAGE_INTERVAL, default 1s: how often usage deltas are shared
}

// FromEnv reads Options from the environment.
func FromEnv() (Options, error) {
	o := Options{
		RedisURL:       strings.TrimSpace(os.Getenv("BIFROST_CLUSTER_REDIS_URL")),
		Prefix:         strings.TrimSpace(os.Getenv("BIFROST_CLUSTER_CHANNEL_PREFIX")),
		ReconcileEvery: 60 * time.Second,
		UsageEvery:     time.Second,
	}
	if o.Prefix == "" {
		o.Prefix = "bifrost:cluster"
	}
	for env, dst := range map[string]*time.Duration{
		"BIFROST_CLUSTER_RECONCILE_INTERVAL": &o.ReconcileEvery,
		"BIFROST_CLUSTER_USAGE_INTERVAL":     &o.UsageEvery,
	} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return o, fmt.Errorf("%s must be a positive duration such as 30s, got %q", env, v)
			}
			*dst = d
		}
	}
	return o, nil
}

// Enabled reports whether clustering is configured.
func (o Options) Enabled() bool { return o.RedisURL != "" }

// envelope is every message on the bus.
type envelope struct {
	Node   string       `json:"node"`
	Config *configEvent `json:"config,omitempty"`
	Usage  *usageReport `json:"usage,omitempty"`
}

// configEvent names the write that changed configuration on the sending node.
type configEvent struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// Bus publishes and receives cluster messages on one Redis channel.
type Bus struct {
	client  *redis.Client
	channel string
	node    string
	logger  schemas.Logger
	// published, when set, hears the outcome of every publish (nil error on success).
	published func(error)
}

// NewBus connects to Redis.
func NewBus(ctx context.Context, o Options, logger schemas.Logger) (*Bus, error) {
	opts, err := redis.ParseURL(o.RedisURL)
	if err != nil {
		return nil, fmt.Errorf("invalid BIFROST_CLUSTER_REDIS_URL: %w", err)
	}
	client := redis.NewClient(opts)
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("cluster redis is unreachable: %w", err)
	}
	return &Bus{client: client, channel: o.Prefix + ":events", node: uuid.NewString(), logger: logger}, nil
}

// Node is this node's ID on the bus.
func (b *Bus) Node() string { return b.node }

// Publish sends a message to every other node. Errors are logged: a missed message is repaired by
// the periodic reconcile.
func (b *Bus) Publish(ctx context.Context, e envelope) {
	e.Node = b.node
	data, err := json.Marshal(e)
	if err != nil {
		b.logger.Warn("[cluster] failed to encode message: %v", err)
		return
	}
	err = b.client.Publish(ctx, b.channel, data).Err()
	if err != nil {
		b.logger.Warn("[cluster] failed to publish message: %v", err)
	}
	if b.published != nil {
		b.published(err)
	}
}

// Subscribe delivers every message from other nodes to handle until ctx ends. go-redis
// resubscribes on its own after a connection loss.
func (b *Bus) Subscribe(ctx context.Context, handle func(envelope)) {
	sub := b.client.Subscribe(ctx, b.channel)
	go func() {
		defer sub.Close()
		ch := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				var e envelope
				if err := json.Unmarshal([]byte(msg.Payload), &e); err != nil {
					b.logger.Warn("[cluster] dropping malformed message: %v", err)
					continue
				}
				if e.Node == b.node {
					continue
				}
				handle(e)
			}
		}
	}()
}

// Close releases the Redis connection.
func (b *Bus) Close() error { return b.client.Close() }

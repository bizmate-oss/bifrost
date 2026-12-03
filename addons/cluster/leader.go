package cluster

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
)

const (
	leaderLockKey = "addon_cluster_leader"
	leaderTTL     = 90 * time.Second
	leaderRenew   = 30 * time.Second
)

// Leader elects one node through a lease in the config store's distributed_locks table. The
// holder renews the lease; when it stops or dies the lease expires and another node takes it.
type Leader struct {
	lock *configstore.DistributedLock
	held atomic.Bool
}

// NewLeader returns an election over store. Run starts it.
func NewLeader(store configstore.LockStore, logger schemas.Logger) (*Leader, error) {
	lock, err := configstore.NewDistributedLockManager(store, logger).NewLockWithTTL(leaderLockKey, leaderTTL)
	if err != nil {
		return nil, err
	}
	return &Leader{lock: lock}, nil
}

// IsLeader reports whether this node holds the lease.
func (l *Leader) IsLeader(context.Context) bool { return l.held.Load() }

// Run takes or renews the lease every renew interval until ctx ends. The lease is never released
// early: a stopped leader's lease expires within leaderTTL and the next node takes it.
func (l *Leader) Run(ctx context.Context, renew time.Duration) {
	l.tick(ctx)
	t := time.NewTicker(renew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.tick(ctx)
		}
	}
}

func (l *Leader) tick(ctx context.Context) {
	if l.held.Load() && l.lock.Extend(ctx) == nil {
		return
	}
	ok, err := l.lock.TryLock(ctx)
	l.held.Store(err == nil && ok)
}

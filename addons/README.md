# Bifrost add-ons

Scoped management API keys and a simple cluster mode for OSS Bifrost. They're built as a separate binary from `addons/cmd/bifrost-http`, and no upstream file is modified, so this folder survives upstream pulls.

```bash
addons/build.sh                 # UI + binary -> tmp/bifrost-http-addons
SKIP_UI=1 addons/build.sh       # binary only
OUT=/path/bin VERSION=1.2.3 addons/build.sh
```

After pulling upstream, run `addons/build.sh` again. It copies the third-party `replace` lines from `transports/go.mod`, rebuilds the UI from upstream `ui/` with the overlay in `addons/ui/` on top, and runs typecheck and the i18n check.

## API keys

- **Where to manage them:** Settings → API Keys, or `GET/POST /api/api-keys` and `DELETE /api/api-keys/{id}`. Only the admin can do this; an API key can never manage keys.
- **How to use one:** send `Authorization: Bearer bfk_…` on `/api/*` routes. Keys only work while dashboard auth is enabled.
- **Permissions:** `<resource>:read`, `<resource>:write` (write includes read), or `<resource>` (same as write).
  - The resource is the first path segment after `/api/`, for example `providers`, `governance`, `logs` or `config`.
  - `*` matches every resource.
- **What a key cannot do:** change the admin login (username, password, or turning auth on or off).
- **Expiry:** optional. Use `YYYY-MM-DD` (the key expires at the end of that day, UTC) or RFC 3339.

## Cluster

Several nodes share one **Postgres** config store and a **Redis** instance:

| Env | Default | |
|---|---|---|
| `BIFROST_CLUSTER_REDIS_URL` | empty (cluster off) | `redis://:pass@host:6379/0` |
| `BIFROST_CLUSTER_CHANNEL_PREFIX` | `bifrost:cluster` | |
| `BIFROST_CLUSTER_RECONCILE_INTERVAL` | `60s` | full reconcile safety net |
| `BIFROST_CLUSTER_USAGE_INTERVAL` | `1s` | budget/rate-limit sharing |

- **Config changes:** a management write on any node tells its peers, and each peer reloads from the database within about 250 ms. This covers providers and keys, virtual keys and governance, MCP clients, plugins, settings, auth and pricing.
- **Budgets and rate limits:** each node shares its usage every interval, so limits apply to the whole cluster. They are eventually consistent, so a burst inside one interval can briefly go over a limit.
- **Pricing sync:** only one node, the leader, downloads the pricing datasheet. The other nodes reload prices from the database after it syncs. The leader holds a lease in `distributed_locks` that it renews every 30s. If it stops, its lease expires within 90s and another node takes over.

- **Dashboard** (System Health), API under `/api/cluster/*` (resource `cluster` for API keys):
  - **Nodes** (`nodes`): every node with a heartbeat in the last 15s: CPU, memory, goroutines, requests/s, leader.
  - **Storage** (`storage`): config and logs stores (version, size, this node's pool) and Redis. Slow queries on Postgres: statements running for over 1s, and the slowest on average when `pg_stat_statements` is in `shared_preload_libraries` and created with `CREATE EXTENSION pg_stat_statements` (the add-on never installs it).
  - **In-Memory Data** (`memory`): entries and estimated size of each live-store structure, per node; each node publishes its snapshot every 30s.
  - **Settings** (`settings`): the cluster settings above, read-only, Redis password masked.
  - **Incidents** (`incidents`): what each node saw go wrong, kept in Redis (last 1000). Conditions stay open until the node that saw them sees them recover: config or logs store not answering a ping (checked every 5s), Redis heartbeat or message publish failing, a reconcile pass with failed steps, memory over 90% of `GOMEMLIMIT` (only checked when it is set). Events: the leader records a node whose heartbeat disappears, and a node records becoming leader. An open incident whose node is gone shows as "Node gone". Changes made while Redis is down are held on the node (up to 200) and written when it returns.
  - Storage and In-Memory Data also work with clustering off, for the local node.

Limits:
- Other background jobs (budget resets, log retention, cleanup sweeps) still run on every node. They're idempotent or already lock-guarded upstream.
- Changes that don't come through a management API call reach peers only at the next periodic reconcile. This covers feature flags, OAuth token refreshes and MCP discovery caches.
- Put a load balancer in front of the nodes. Sessions live in Postgres, so no sticky sessions are needed.

## Docker image and Helm

```bash
# from the repository root; the image's runtime is identical to the upstream one
docker buildx build --platform linux/amd64 -f addons/Dockerfile \
  --build-arg VERSION=2.4.0-addons -t registry.example.com/your-org/bifrost-addons:2.4.0-addons --push .
```

Deploy it with the standard chart in `helm-charts/bifrost`:

| Replicas | Database | Values file |
|---|---|---|
| 1 | SQLite on the pod's volume | [deploy/values-single.yaml](deploy/values-single.yaml) |
| 2 or more | external Postgres + Redis | [deploy/values-cluster.yaml](deploy/values-cluster.yaml) |

Each file's header lists the secrets to create first. SQLite can't be shared, so never raise `replicaCount` or turn on autoscaling with the single-node file. The chart doesn't stop you: each pod would get its own volume and act as a separate gateway. A node started with `BIFROST_CLUSTER_REDIS_URL` on SQLite refuses to start. Leave the chart's `bifrost.cluster` (Enterprise gossip) disabled.

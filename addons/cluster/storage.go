package cluster

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
)

const (
	activeQueryMin = time.Second // a running statement is listed once it runs this long
	slowQueryLimit = 10
	queryTextMax   = 500
)

// ActiveQuery is a statement running on the database right now.
type ActiveQuery struct {
	PID        int64   `json:"pid"`
	State      string  `json:"state"`
	WaitEvent  string  `json:"wait_event,omitempty"`
	DurationMs float64 `json:"duration_ms"`
	Query      string  `json:"query"`
}

// StatementStats is one normalized statement from pg_stat_statements.
type StatementStats struct {
	Query   string  `json:"query"`
	Calls   int64   `json:"calls"`
	MeanMs  float64 `json:"mean_ms"`
	MaxMs   float64 `json:"max_ms"`
	TotalMs float64 `json:"total_ms"`
	Rows    int64   `json:"rows"`
}

// sqlStoreStatus reports a SQL-backed store: reachability, this node's pool and, on Postgres,
// server version, database size, connections and slow queries.
func sqlStoreStatus(ctx context.Context, kind string, db *gorm.DB) StoreStatus {
	s := StoreStatus{Kind: kind, Type: db.Dialector.Name()}
	sqlDB, err := db.DB()
	if err != nil {
		s.Error = err.Error()
		return s
	}
	t := time.Now()
	if err := sqlDB.PingContext(ctx); err != nil {
		s.Error = err.Error()
		return s
	}
	s.Reachable, s.LatencyMs = true, ms(time.Since(t))
	p := sqlDB.Stats()
	s.Pool = &PoolStats{MaxOpen: p.MaxOpenConnections, Open: p.OpenConnections, InUse: p.InUse, Idle: p.Idle,
		WaitCount: p.WaitCount, WaitMs: ms(p.WaitDuration), MaxIdleClose: p.MaxIdleClosed}
	if s.Type != "postgres" {
		return s
	}
	db = db.WithContext(ctx)
	_ = db.Raw("SHOW server_version").Scan(&s.Version).Error
	_ = db.Raw("SELECT pg_database_size(current_database())").Scan(&s.SizeBytes).Error
	var conns int64
	if db.Raw("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()").Scan(&conns).Error == nil {
		s.Details = map[string]any{"server_connections": conns}
	}
	s.ActiveQueries = activeQueries(db)
	s.TopStatements, s.StatementsError = topStatements(db)
	return s
}

// activeQueries lists statements on this database running longer than activeQueryMin, longest
// first. It needs no extension. Query text is cut to queryTextMax characters.
func activeQueries(db *gorm.DB) []ActiveQuery {
	var out []ActiveQuery
	_ = db.Raw(`SELECT pid, state, COALESCE(wait_event, '') AS wait_event,
			EXTRACT(EPOCH FROM (clock_timestamp() - query_start)) * 1000 AS duration_ms,
			LEFT(query, ?) AS query
		FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
			AND state <> 'idle' AND query_start IS NOT NULL
			AND clock_timestamp() - query_start > make_interval(secs => ?)
		ORDER BY query_start
		LIMIT ?`, queryTextMax, activeQueryMin.Seconds(), slowQueryLimit).Scan(&out).Error
	return out
}

// topStatements lists this database's slowest statements on average from pg_stat_statements
// (Postgres 13+ column names). Without the extension it returns why, so the page can say how to
// enable it; the add-on never installs the extension itself.
func topStatements(db *gorm.DB) ([]StatementStats, string) {
	var installed bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_stat_statements')").Scan(&installed).Error; err != nil {
		return nil, err.Error()
	}
	if !installed {
		return nil, "pg_stat_statements is not installed: add it to shared_preload_libraries and run CREATE EXTENSION pg_stat_statements"
	}
	var out []StatementStats
	err := db.Raw(`SELECT LEFT(s.query, ?) AS query, s.calls, s.mean_exec_time AS mean_ms,
			s.max_exec_time AS max_ms, s.total_exec_time AS total_ms, s.rows
		FROM pg_stat_statements s
		JOIN pg_database d ON d.oid = s.dbid AND d.datname = current_database()
		WHERE s.calls > 0
		ORDER BY s.mean_exec_time DESC
		LIMIT ?`, queryTextMax, slowQueryLimit).Scan(&out).Error
	if err != nil {
		return nil, fmt.Sprintf("failed to read pg_stat_statements: %v", err)
	}
	return out, ""
}

package store

import (
	"context"
	"database/sql"
	"strings"
)

// Single-SELECT hop-deduplicated queries for depths 1..MaxDepth so SQLite
// evaluates each call under one implicit WAL snapshot without re-expanding
// previously visited pubkeys across paths.
const (
	reachablePubkeysDepth1SQL = `
SELECT target_pubkey
  FROM follow_edges
 WHERE owner_pubkey = ?1 AND target_pubkey != ?1
 ORDER BY target_pubkey ASC`

	reachablePubkeysDepth2SQL = `
WITH hop1(pubkey) AS (
  SELECT target_pubkey
    FROM follow_edges
   WHERE owner_pubkey = ?1 AND target_pubkey != ?1
),
hop2(pubkey) AS (
  SELECT DISTINCT fe.target_pubkey
    FROM follow_edges fe
    JOIN hop1 h1 ON fe.owner_pubkey = h1.pubkey
   WHERE fe.target_pubkey != ?1
     AND fe.target_pubkey NOT IN (SELECT pubkey FROM hop1)
)
SELECT pubkey
  FROM (
    SELECT pubkey, 1 AS d FROM hop1
    UNION ALL
    SELECT pubkey, 2 AS d FROM hop2
  )
 ORDER BY d ASC, pubkey ASC`

	reachablePubkeysDepth3SQL = `
WITH hop1(pubkey) AS (
  SELECT target_pubkey
    FROM follow_edges
   WHERE owner_pubkey = ?1 AND target_pubkey != ?1
),
hop2(pubkey) AS (
  SELECT DISTINCT fe.target_pubkey
    FROM follow_edges fe
    JOIN hop1 h1 ON fe.owner_pubkey = h1.pubkey
   WHERE fe.target_pubkey != ?1
     AND fe.target_pubkey NOT IN (SELECT pubkey FROM hop1)
),
hop3(pubkey) AS (
  SELECT DISTINCT fe.target_pubkey
    FROM follow_edges fe
    JOIN hop2 h2 ON fe.owner_pubkey = h2.pubkey
   WHERE fe.target_pubkey != ?1
     AND fe.target_pubkey NOT IN (SELECT pubkey FROM hop1)
     AND fe.target_pubkey NOT IN (SELECT pubkey FROM hop2)
)
SELECT pubkey
  FROM (
    SELECT pubkey, 1 AS d FROM hop1
    UNION ALL
    SELECT pubkey, 2 AS d FROM hop2
    UNION ALL
    SELECT pubkey, 3 AS d FROM hop3
  )
 ORDER BY d ASC, pubkey ASC`
)

// dbQuerier is the read-only surface shared by *sql.DB and *sql.Tx that
// scanReachablePubkeysWithin needs. Keeping the helper polymorphic lets the
// snapshot-consistency test pin the read inside its own *sql.Tx without the
// production path paying for an extra BEGIN/COMMIT round-trip.
type dbQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// ReachablePubkeysWithin returns distinct pubkeys reachable from owner within
// depth hops over follow_edges after ClampDepth. Results are ordered by minimum
// hop distance, then pubkey ascending (not parent-discovery order like a
// hand-rolled BFS).
//
// Empty owner, nil store/db, or non-positive depth after clamp yields (nil, nil).
//
// SQLite gives single-statement snapshot isolation for any one SELECT, so this
// runs as a bare QueryContext rather than wrapping the read in BeginTx; that
// avoids Begin/Commit round-trips on a hot path while preserving the same
// single-query snapshot as the old read-only transaction wrapper.
func (s *Store) ReachablePubkeysWithin(ctx context.Context, owner string, depth int) ([]string, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" || s == nil || s.db == nil {
		return nil, nil
	}
	depth = ClampDepth(depth)
	if depth <= 0 {
		return nil, nil
	}
	return scanReachablePubkeysWithin(ctx, s.db, owner, depth)
}

func scanReachablePubkeysWithin(ctx context.Context, q dbQuerier, owner string, depth int) ([]string, error) {
	var query string
	switch ClampDepth(depth) {
	case 1:
		query = reachablePubkeysDepth1SQL
	case 2:
		query = reachablePubkeysDepth2SQL
	default:
		query = reachablePubkeysDepth3SQL
	}
	rows, err := q.QueryContext(ctx, query, owner)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var pk string
		if err := rows.Scan(&pk); err != nil {
			return nil, err
		}
		out = append(out, pk)
	}
	return out, rows.Err()
}

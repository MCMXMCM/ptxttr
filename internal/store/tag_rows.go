package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"time"

	"ptxt-nstr/internal/nostrx"
)

// tagRowlessKinds keep no rows in tags. Follow and mute lists carry up to
// thousands of p tags each, and follow_edges and mute_list_pubkeys already
// project everything the server reads from them, so indexing their tags made
// them the largest share of the database.
var tagRowlessKinds = []int{nostrx.KindFollowList, nostrx.KindMuteList}

func storesTagRows(kind int) bool {
	return !slices.Contains(tagRowlessKinds, kind)
}

const (
	tagSweepCursorKey = "tags_sweep.cursor"
	tagSweepDoneAtKey = "tags_sweep.done_at"
	// Each window is one short write transaction, so a large backlog never
	// holds the write lock for long; a pass examines at most
	// tagSweepWindowRows*tagSweepMaxWindows rows.
	tagSweepWindowRows = 10000
	tagSweepMaxWindows = 16
	// Once a full pass has cleaned the table, nothing new should go stale:
	// deletes cascade and tagRowlessKinds write no rows. Recheck weekly.
	tagSweepRest = 7 * 24 * time.Hour
)

// sweepStaleTags deletes tag rows nothing reads: rows whose event is gone
// (before foreign keys were enabled on every pooled connection, deletes did
// not cascade) and rows of tagRowlessKinds written before those kinds stopped
// storing them. It walks tags by rowid from a cursor kept in app_meta, so the
// work spreads across prune passes and survives restarts.
func (s *Store) sweepStaleTags(ctx context.Context, windowRows, maxWindows int) (int64, error) {
	if s == nil || s.db == nil || windowRows <= 0 || maxWindows <= 0 {
		return 0, nil
	}
	cursor, err := s.appMetaInt64(ctx, tagSweepCursorKey)
	if err != nil {
		return 0, err
	}
	if cursor == 0 {
		doneAt, err := s.appMetaInt64(ctx, tagSweepDoneAtKey)
		if err != nil {
			return 0, err
		}
		if doneAt > 0 && time.Since(time.Unix(doneAt, 0)) < tagSweepRest {
			return 0, nil
		}
	}
	var deleted int64
	for range maxWindows {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		var end sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `SELECT MAX(rowid) FROM (
			SELECT rowid FROM tags WHERE rowid > ? ORDER BY rowid LIMIT ?
		)`, cursor, windowRows).Scan(&end); err != nil {
			return deleted, err
		}
		if !end.Valid {
			return deleted, s.SetAppMetaBatch(ctx, map[string]string{
				tagSweepCursorKey: "0",
				tagSweepDoneAtKey: strconv.FormatInt(time.Now().Unix(), 10),
			})
		}
		n, err := s.deleteStaleTagRange(ctx, cursor, end.Int64)
		deleted += n
		if err != nil {
			return deleted, err
		}
		cursor = end.Int64
	}
	return deleted, s.SetAppMeta(ctx, tagSweepCursorKey, strconv.FormatInt(cursor, 10))
}

func (s *Store) deleteStaleTagRange(ctx context.Context, afterRowID, throughRowID int64) (int64, error) {
	args := make([]any, 0, 2+len(tagRowlessKinds))
	args = append(args, afterRowID, throughRowID)
	for _, kind := range tagRowlessKinds {
		args = append(args, kind)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	result, err := s.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM tags WHERE rowid IN (
		SELECT t.rowid FROM tags t
		LEFT JOIN events e ON e.id = t.event_id
		WHERE t.rowid > ? AND t.rowid <= ?
		AND (e.id IS NULL OR e.kind IN (%s))
	)`, placeholders(len(tagRowlessKinds))), args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Store) appMetaInt64(ctx context.Context, key string) (int64, error) {
	value, ok, err := s.AppMeta(ctx, key)
	if err != nil || !ok {
		return 0, err
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, nil
	}
	return parsed, nil
}

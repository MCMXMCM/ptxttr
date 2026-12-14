package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	defaultShareArtifactMaxAge  = 90 * 24 * time.Hour
	defaultShareArtifactMaxRows = 10000
)

type ShareArtifactRecord struct {
	Token          string
	ViewerPubkey   string
	NoteID         string
	RootID         string
	ParentID       string
	Surface        string
	HasImage       bool
	ImageURL       string
	LiveThreadURL  string
	PayloadJSON    string
	CreatedAt      int64
	LastAccessedAt int64
}

func (s *Store) CreateShareArtifact(ctx context.Context, rec ShareArtifactRecord) error {
	if s == nil || s.db == nil || rec.Token == "" || rec.NoteID == "" || rec.Surface == "" || rec.LiveThreadURL == "" || rec.PayloadJSON == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Keep the new link available even when many artifacts share a timestamp.
	// Prune on share creation so event ingestion and retention settings are independent.
	if _, err = tx.ExecContext(ctx, `DELETE FROM share_artifacts WHERE last_accessed_at < ?`, time.Now().Add(-defaultShareArtifactMaxAge).Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM share_artifacts WHERE rowid IN (
		SELECT rowid FROM share_artifacts ORDER BY last_accessed_at DESC, rowid DESC LIMIT -1 OFFSET ?
	)`, defaultShareArtifactMaxRows-1); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO share_artifacts(
			token, viewer_pubkey, note_id, root_id, parent_id, surface, has_image, image_url, live_thread_url, payload_json, created_at, last_accessed_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Token,
		rec.ViewerPubkey,
		rec.NoteID,
		rec.RootID,
		rec.ParentID,
		rec.Surface,
		boolToInt(rec.HasImage),
		rec.ImageURL,
		rec.LiveThreadURL,
		rec.PayloadJSON,
		rec.CreatedAt,
		rec.LastAccessedAt,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ShareArtifactByToken(ctx context.Context, token string) (*ShareArtifactRecord, bool, error) {
	if s == nil || s.db == nil || token == "" {
		return nil, false, nil
	}
	var rec ShareArtifactRecord
	var hasImage int
	err := s.db.QueryRowContext(ctx, `SELECT
			token, viewer_pubkey, note_id, root_id, parent_id, surface, has_image, image_url, live_thread_url, payload_json, created_at, last_accessed_at
		FROM share_artifacts WHERE token = ?`, token).Scan(
		&rec.Token,
		&rec.ViewerPubkey,
		&rec.NoteID,
		&rec.RootID,
		&rec.ParentID,
		&rec.Surface,
		&hasImage,
		&rec.ImageURL,
		&rec.LiveThreadURL,
		&rec.PayloadJSON,
		&rec.CreatedAt,
		&rec.LastAccessedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rec.HasImage = hasImage != 0
	return &rec, true, nil
}

func (s *Store) TouchShareArtifact(ctx context.Context, token string, lastAccessedAt int64) error {
	if s == nil || s.db == nil || token == "" || lastAccessedAt <= 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE share_artifacts
		SET last_accessed_at = ?
		WHERE token = ? AND last_accessed_at < ?`, lastAccessedAt, token, lastAccessedAt)
	return err
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

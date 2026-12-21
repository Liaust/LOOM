package searchstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Read returns the privately stored projection for an exact object key. A nil
// result means there is no readable payload. Callers must still obtain current
// Core admission before serving results.
func Read(ctx context.Context, db *sql.DB, key ObjectKey) (*Projection, error) {
	if !key.valid() {
		return nil, ErrInvalid
	}
	tx, err := begin(ctx, db, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := checkTarget(ctx, tx, readerRole); err != nil {
		return nil, err
	}
	version, err := openProjection(ctx, tx, ownerRole)
	if err != nil {
		return nil, err
	}
	if version >= 2 {
		return readPassageProjection(ctx, tx, key)
	}
	return readProjection(ctx, tx, key)
}

func readProjection(ctx context.Context, tx *sql.Tx, key ObjectKey) (*Projection, error) {
	const query = `SELECT document FROM search_projection.payload
WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1, $2, $3, $4, $5)`
	var raw []byte
	err := tx.QueryRowContext(ctx, query, key.args()...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, operationError(ctx, err)
	}
	return decodeProjection(ctx, raw)
}

func decodeProjection(ctx context.Context, raw []byte) (*Projection, error) {
	var p Projection
	if err := json.Unmarshal(raw, &p); err != nil || !p.valid() {
		return nil, ErrSchema
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &p, nil
}

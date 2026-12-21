package searchstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

var ErrGenerationConflict = errors.New("search projection generation conflicts")

type PublicationOutcome string

const (
	PublicationApplied PublicationOutcome = "applied"
	PublicationReplay  PublicationOutcome = "replay"
	PublicationStale   PublicationOutcome = "stale"
)

// Publish replaces the complete payload for the key at a generation supplied
// by the producer. The producer must check current authority and advance the
// generation for any change. An event hint alone cannot authorize publication.
// Chunks are stored in identifier order and replay treats their input order as
// immaterial.
func Publish(ctx context.Context, db *sql.DB, key ObjectKey, generation int64, p Projection) (PublicationOutcome, error) {
	change, err := preparePublication(key, generation, p)
	if err != nil {
		return "", err
	}
	return writePublication(ctx, db, change)
}

// Withdraw explicitly removes the readable payload while keeping the key and
// generation so older work cannot restore withdrawn content. A producer must
// withdraw the old key when the object loses access or moves scope.
func Withdraw(ctx context.Context, db *sql.DB, key ObjectKey, generation int64) (PublicationOutcome, error) {
	if !key.valid() || generation <= 0 {
		return "", ErrInvalid
	}
	return writePublication(ctx, db, publication{key: key, generation: generation})
}

type publication struct {
	key        ObjectKey
	generation int64
	document   []byte // nil means explicit withdrawal
}

func preparePublication(key ObjectKey, generation int64, p Projection) (publication, error) {
	if !key.valid() || generation <= 0 || !p.valid() {
		return publication{}, ErrInvalid
	}
	p.Chunks = slices.Clone(p.Chunks)
	slices.SortFunc(p.Chunks, func(a, b Chunk) int { return strings.Compare(a.ID, b.ID) })
	document, err := json.Marshal(p)
	if err != nil {
		return publication{}, ErrInvalid
	}
	return publication{key: key, generation: generation, document: document}, nil
}

func writePublication(ctx context.Context, db *sql.DB, change publication) (PublicationOutcome, error) {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	if err := checkTarget(ctx, tx, writerRole); err != nil {
		return "", err
	}
	version, err := openProjection(ctx, tx, ownerRole)
	if err != nil {
		return "", err
	}
	if version == 1 {
		return commitPublication(ctx, tx, change)
	}
	return commitPublicationVersion(ctx, tx, change, version)
}

func commitPublication(ctx context.Context, tx *sql.Tx, change publication) (PublicationOutcome, error) {
	if err := checkVersion(ctx, tx); err != nil {
		return "", err
	}
	return commitPublicationVersion(ctx, tx, change, 1)
}

func commitPublicationVersion(ctx context.Context, tx *sql.Tx, change publication, version int) (PublicationOutcome, error) {
	outcome, err := applyPublication(ctx, tx, change, version)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", operationError(ctx, err)
	}
	return outcome, nil
}

func applyPublication(ctx context.Context, tx *sql.Tx, change publication, version int) (PublicationOutcome, error) {
	// JSON documents are nonempty objects, so the digest of nil is reserved
	// for a withdrawal. The digest covers all metadata and chunks.
	digest := sha256.Sum256(change.document)
	const advance = `INSERT INTO search_projection.frontier AS current
    (box_id, scope_id, project_id, root_id, object_id, generation, fingerprint)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (box_id, scope_id, project_id, root_id, object_id)
DO UPDATE SET generation = EXCLUDED.generation, fingerprint = EXCLUDED.fingerprint
WHERE current.generation < EXCLUDED.generation
RETURNING generation`
	var generation int64
	err := tx.QueryRowContext(ctx, advance, append(change.key.args(), change.generation, digest[:])...).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		// The attempted UPSERT holds the conflicting key locked even when the
		// WHERE clause prevents an update. Read the winner in a fresh statement
		// snapshot so concurrent inserts and updates have the same ordering.
		return classifyUnchanged(ctx, tx, change, digest[:])
	}
	if err != nil {
		return "", operationError(ctx, err)
	}
	if version >= 2 {
		err = replacePassagePayload(ctx, tx, change)
	} else {
		err = replacePayload(ctx, tx, change)
	}
	if err != nil {
		return "", err
	}
	return PublicationApplied, nil
}

func classifyUnchanged(ctx context.Context, tx *sql.Tx, change publication, digest []byte) (PublicationOutcome, error) {
	const read = `SELECT generation, fingerprint FROM search_projection.frontier
WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1, $2, $3, $4, $5)`
	var generation int64
	var storedDigest []byte
	if err := tx.QueryRowContext(ctx, read, change.key.args()...).Scan(&generation, &storedDigest); err != nil {
		return "", operationError(ctx, err)
	}
	switch {
	case generation > change.generation:
		return PublicationStale, nil
	case generation < change.generation:
		return "", ErrSchema
	case bytes.Equal(storedDigest, digest):
		return PublicationReplay, nil
	default:
		return "", ErrGenerationConflict
	}
}

const deletePayload = `DELETE FROM search_projection.payload
WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1, $2, $3, $4, $5)`

func replacePayload(ctx context.Context, tx *sql.Tx, change publication) error {
	const replace = `INSERT INTO search_projection.payload
    (box_id, scope_id, project_id, root_id, object_id, document)
VALUES ($1, $2, $3, $4, $5, $6::jsonb)
ON CONFLICT (box_id, scope_id, project_id, root_id, object_id)
DO UPDATE SET document = EXCLUDED.document`
	query, args := deletePayload, change.key.args()
	if change.document != nil {
		query, args = replace, append(args, string(change.document))
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return operationError(ctx, err)
	}
	return nil
}

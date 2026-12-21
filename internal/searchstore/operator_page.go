package searchstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
)

// OperatorPage is private to the pipe between the configured Core owner and
// Search writer. Source can name a whole root or one previously bound object.
// A nil projection is exact negative evidence for an entry in this page.
type OperatorPage struct {
	Source     ObjectKey           `json:"source"`
	After      string              `json:"after,omitempty"`
	Generation int64               `json:"generation"`
	Entries    []OperatorPageEntry `json:"entries,omitempty"`
	More       bool                `json:"more,omitempty"`
}

type OperatorPageEntry struct {
	ObjectID   string      `json:"object_id"`
	Projection *Projection `json:"projection,omitempty"`
}

type OperatorPageReceipt struct {
	Changed   int    `json:"changed"`
	NextAfter string `json:"next_after,omitempty"`
}

func ReadOperatorPage(ctx context.Context, core *knowledge.Service, source ObjectKey, after string, withdraw bool) (OperatorPage, error) {
	target := knowledge.NotesSearchAdmissionTarget{BoxID: source.BoxID, ScopeID: source.ScopeID, ProjectID: source.ProjectID}
	read, err := core.ReadSearchOperatorPage(ctx, target, source.RootID, source.ObjectID, after, withdraw)
	if err != nil {
		return OperatorPage{}, err
	}
	page := OperatorPage{Source: source, After: after, Generation: read.Generation, More: read.More}
	for _, current := range read.Entries {
		entry := OperatorPageEntry{ObjectID: current.Request.Source.KnowledgeObjectID}
		if len(current.Body.Chunks) != 0 {
			projection := corePassageProjection(current.Request, current.Body)
			if projection.valid() {
				entry.Projection = &projection
			} else if source.ObjectID != "" {
				return OperatorPage{}, ErrInvalid
			}
		}
		page.Entries = append(page.Entries, entry)
	}
	return page, nil
}

func ApplyOperatorPage(ctx context.Context, db *sql.DB, expected ObjectKey, page OperatorPage) (OperatorPageReceipt, error) {
	changes, err := page.publications(expected)
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	tx, err := begin(ctx, db, false)
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	defer tx.Rollback()
	if err := checkTarget(ctx, tx, writerRole); err != nil {
		return OperatorPageReceipt{}, err
	}
	version, err := openProjection(ctx, tx, ownerRole)
	if err != nil {
		return OperatorPageReceipt{}, err
	}
	// An older schema must be empty before its ranked upgrade. Only allow
	// withdrawals there, so commissioning cannot prevent the upgrade.
	for _, change := range changes {
		if change.document != nil && version != 3 {
			return OperatorPageReceipt{}, ErrSchema
		}
	}
	return commitOperatorPage(ctx, tx, version, page, changes)
}

func (page OperatorPage) publications(expected ObjectKey) ([]publication, error) {
	if page.Source != expected || expected.ProjectID == "" || !expected.validSource() || page.Generation <= 0 ||
		len(page.Entries) > knowledge.SearchOperatorPageSize ||
		(page.More && len(page.Entries) != knowledge.SearchOperatorPageSize) ||
		(page.After != "" && !typedID(ids.KnowledgeObjectPrefix, page.After)) {
		return nil, ErrInvalid
	}
	if expected.ObjectID != "" && (page.More || page.After != "" || len(page.Entries) != 1 || page.Entries[0].ObjectID != expected.ObjectID) {
		return nil, ErrInvalid
	}
	key := expected
	changes := make([]publication, 0, len(page.Entries))
	last := page.After
	for _, entry := range page.Entries {
		if entry.ObjectID <= last || !typedID(ids.KnowledgeObjectPrefix, entry.ObjectID) {
			return nil, ErrInvalid
		}
		key.ObjectID = entry.ObjectID
		change := publication{key: key, generation: page.Generation}
		if entry.Projection != nil {
			version, managed := strings.CutPrefix(entry.Projection.SourceRevision, "object_version:")
			if !managed || !typedID(ids.ObjectVersionPrefix, version) || len(entry.Projection.Chunks) == 0 {
				return nil, ErrInvalid
			}
			var err error
			change, err = preparePublication(key, page.Generation, *entry.Projection)
			if err != nil {
				return nil, err
			}
		}
		changes = append(changes, change)
		last = entry.ObjectID
	}
	return changes, nil
}

func commitOperatorPage(ctx context.Context, tx *sql.Tx, version int, page OperatorPage, changes []publication) (OperatorPageReceipt, error) {
	if page.Source.ObjectID == "" {
		// Serialize collection reconciliation for one root. Gap withdrawals and
		// explicit entries commit together. The per-key frontier still fences
		// older individual and collection observations.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('loom.search.pages:'||$1::text,0))`, page.Source.RootID); err != nil {
			return OperatorPageReceipt{}, operationError(ctx, err)
		}
		missing, err := operatorPageGaps(ctx, tx, page)
		if err != nil {
			return OperatorPageReceipt{}, err
		}
		changes = append(changes, missing...)
		slices.SortFunc(changes, func(a, b publication) int { return strings.Compare(a.key.ObjectID, b.key.ObjectID) })
	}
	var receipt OperatorPageReceipt
	if len(changes) > knowledge.SearchOperatorPageSize {
		changes = changes[:knowledge.SearchOperatorPageSize]
		page.More = true
	}
	for _, change := range changes {
		changed, err := applyOperatorPublication(ctx, tx, change, version)
		if err != nil {
			return OperatorPageReceipt{}, err
		}
		if changed {
			receipt.Changed++
		}
	}
	if page.More {
		receipt.NextAfter = changes[len(changes)-1].key.ObjectID
	}
	if err := tx.Commit(); err != nil {
		return OperatorPageReceipt{}, operationError(ctx, err)
	}
	return receipt, nil
}

func operatorPageGaps(ctx context.Context, tx *sql.Tx, page OperatorPage) ([]publication, error) {
	// Core has no Search access. The writer intersects negative range evidence
	// with its own live projection, which also removes keys missing entirely
	// from the Core catalog. Never query outside the selected source or range.
	keys := make([]string, 0, len(page.Entries))
	through := ""
	for _, entry := range page.Entries {
		keys = append(keys, entry.ObjectID)
		through = entry.ObjectID
	}
	rows, err := tx.QueryContext(ctx, `SELECT object_id FROM search_projection.payload
		WHERE (box_id, scope_id, project_id, root_id)=($1,$2,$3,$4) AND object_id COLLATE "C">$5
		  AND (NOT $6::boolean OR object_id COLLATE "C"<=$7) AND NOT (object_id=ANY($8::text[]))
		ORDER BY object_id COLLATE "C" LIMIT $9`,
		page.Source.BoxID, page.Source.ScopeID, page.Source.ProjectID, page.Source.RootID,
		page.After, page.More, through, keys, knowledge.SearchOperatorPageSize+1)
	if err != nil {
		return nil, operationError(ctx, err)
	}
	defer rows.Close()
	var gaps []publication
	for rows.Next() {
		key := page.Source
		if err := rows.Scan(&key.ObjectID); err != nil {
			return nil, operationError(ctx, err)
		}
		gaps = append(gaps, publication{key: key, generation: page.Generation})
	}
	if err := rows.Err(); err != nil {
		return nil, operationError(ctx, err)
	}
	return gaps, nil
}

func applyOperatorPublication(ctx context.Context, tx *sql.Tx, change publication, version int) (bool, error) {
	// Retain the newest observation even for identical content, so an older
	// different frame cannot overwrite it. Skip payload and index work entirely.
	digest := sha256.Sum256(change.document)
	var gen int64
	var prior []byte
	const read = `SELECT generation,fingerprint FROM search_projection.frontier
		WHERE (box_id,scope_id,project_id,root_id,object_id)=($1,$2,$3,$4,$5) FOR UPDATE`
	err := tx.QueryRowContext(ctx, read, change.key.args()...).Scan(&gen, &prior)
	if err == nil && gen < change.generation && bytes.Equal(prior, digest[:]) {
		_, err := tx.ExecContext(ctx, `UPDATE search_projection.frontier SET generation=$6
			WHERE (box_id,scope_id,project_id,root_id,object_id)=($1,$2,$3,$4,$5)`, append(change.key.args(), change.generation)...)
		if err != nil {
			return false, operationError(ctx, err)
		}
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, operationError(ctx, err)
	}
	outcome, err := applyPublication(ctx, tx, change, version)
	// A first tombstone for a key with no payload does not change retrieval.
	return outcome == PublicationApplied && (change.document != nil || len(prior) != 0), err
}

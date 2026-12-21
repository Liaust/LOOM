package projectplanning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"loom.local/loom/internal/requestctx"
)

type ComparisonRecord struct {
	RecordPreview
	LocalID string
}

type ComparisonChangeKind string

const (
	ComparisonNowObserved     ComparisonChangeKind = "now_observed"
	ComparisonEvidenceChanged ComparisonChangeKind = "evidence_changed"
	ComparisonNotObserved     ComparisonChangeKind = "not_observed"
	ComparisonAbsent          ComparisonChangeKind = "absent_from_covered_evidence"
)

// ComparisonChange compares observations against the immediately preceding
// revision. Absence, even in complete coverage, does not establish deletion.
type ComparisonChange struct {
	Record  Ref
	LocalID string
	Kind    ComparisonChangeKind
}

type ComparisonView struct {
	Receipt            ComparisonReceipt
	Project            ComparisonProject
	Source             ComparisonSource
	SchemaVersion      string
	Inventory          string
	Records            []ComparisonRecord
	Gaps               []Gap
	Changes            []ComparisonChange
	ContentComparisons []ComparisonContent
}

// ReadCurrentComparison returns the current committed observation for the
// authorized selection. It never fills gaps with values from an older revision.
func (s ComparisonStore) ReadCurrentComparison(ctx context.Context, req requestctx.Context, projectID string) (ComparisonView, error) {
	return s.readComparison(ctx, req, projectID, comparisonLookup{})
}

// ReadComparison selects an exact comparison ID from a receipt, including a
// previous comparison linked by the current view.
func (s ComparisonStore) ReadComparison(ctx context.Context, req requestctx.Context, projectID, id string) (ComparisonView, error) {
	if !comparisonIDPattern.MatchString(id) {
		return ComparisonView{}, ErrComparisonInvalid
	}
	return s.readComparison(ctx, req, projectID, comparisonLookup{id: id})
}

// ReadComparisonRevision selects one exact source revision within the current
// trusted selection and LOOM project.
func (s ComparisonStore) ReadComparisonRevision(ctx context.Context, req requestctx.Context, projectID, revision string) (ComparisonView, error) {
	if !revisionPattern.MatchString(revision) {
		return ComparisonView{}, ErrComparisonInvalid
	}
	return s.readComparison(ctx, req, projectID, comparisonLookup{revision: revision})
}

type comparisonLookup struct {
	id       string
	revision string
}

func (s ComparisonStore) readComparison(ctx context.Context, req requestctx.Context, projectID string, lookup comparisonLookup) (ComparisonView, error) {
	ctx, cancel := context.WithTimeout(ctx, comparisonTimeout)
	defer cancel()
	const access = ReadComparisonAccess
	var evidence ComparisonEvidence
	tx, scope, err := s.begin(ctx, req, projectID, access)
	if err != nil {
		return ComparisonView{}, err
	}
	defer tx.Rollback()
	permission, err := s.permission(ctx, tx, req, scope, access, evidence)
	if err != nil {
		return ComparisonView{}, err
	}
	view, resultErr := loadComparisonView(ctx, tx, scope, permission.Source, lookup)
	if resultErr != nil && !errors.Is(resultErr, ErrComparisonNotFound) {
		return ComparisonView{}, resultErr
	}
	if err := s.checkPermission(ctx, tx, req, scope, access, evidence, permission.Source, false); err != nil {
		return ComparisonView{}, err
	}
	if resultErr != nil {
		return ComparisonView{}, resultErr
	}
	if err := tx.Commit(); err != nil {
		return ComparisonView{}, comparisonStoreError(ctx, "finish comparison read", err)
	}
	return view, nil
}

func loadComparisonView(ctx context.Context, tx *sql.Tx, scope comparisonScope, source ComparisonSource, lookup comparisonLookup) (ComparisonView, error) {
	view := ComparisonView{Project: scope.ComparisonProject, Source: source}
	selection := comparisonSourceArgs(scope, source)
	predicate := ""
	switch {
	case lookup.id != "":
		predicate = `AND comparison_id=$8`
		selection = append(selection, lookup.id)
	case lookup.revision != "":
		predicate = `AND source_revision=$8`
		selection = append(selection, lookup.revision)
	}
	var sourceID string
	var rawCurrent, rawPrevious []byte
	err := tx.QueryRowContext(ctx, `
		SELECT src.source_id, c.comparison_id, COALESCE(c.previous_id::text,''), c.source_revision, coalesce(c.event_id, ''),
		       c.captured_at, c.projection, prior.projection
		FROM (SELECT source_id FROM projects.planning_comparison_sources WHERE `+comparisonSourceWhere+`) src
		JOIN LATERAL (
			SELECT comparison_id, previous_id, source_revision, event_id, captured_at, projection
			FROM projects.planning_comparisons WHERE source_id=src.source_id `+predicate+`
			ORDER BY ordinal DESC LIMIT 1
		) c ON true
		LEFT JOIN projects.planning_comparisons prior ON prior.source_id=src.source_id AND prior.comparison_id=c.previous_id
	`, selection...).Scan(&sourceID, &view.Receipt.ID, &view.Receipt.PreviousID, &view.Receipt.SourceRevision,
		&view.Receipt.EventID, &view.Receipt.CapturedAt, &rawCurrent, &rawPrevious)
	if errors.Is(err, sql.ErrNoRows) {
		return ComparisonView{}, ErrComparisonNotFound
	}
	if err != nil {
		return ComparisonView{}, comparisonStoreError(ctx, "read scoped comparison", err)
	}
	current, err := decodeComparisonProjection(rawCurrent)
	if err != nil {
		return ComparisonView{}, err
	}
	var previous comparisonProjection
	if view.Receipt.PreviousID != "" {
		previous, err = decodeComparisonProjection(rawPrevious)
		if err != nil {
			return ComparisonView{}, err
		}
	}
	mapping, err := loadComparisonRefs(ctx, tx, sourceID, view.Receipt)
	if err != nil {
		return ComparisonView{}, err
	}
	view.SchemaVersion, view.Inventory, view.Gaps = current.SchemaVersion, current.Inventory, current.Gaps
	view.Records = make([]ComparisonRecord, 0, len(current.Records))
	for _, row := range current.Records {
		id, ok := mapping[row.Ref]
		if !ok {
			return ComparisonView{}, ErrComparisonStore
		}
		preview := RecordPreview{Item: row.Item, Links: row.Links}
		if current.SchemaVersion == ContentPreviewSchema {
			preview.Content = row.Content.coverage(row.Kind)
		}
		view.Records = append(view.Records, ComparisonRecord{RecordPreview: preview, LocalID: id})
	}
	view.Changes, view.ContentComparisons, err = compareObservations(current, previous, mapping)
	if err != nil {
		return ComparisonView{}, err
	}
	return view, nil
}

func decodeComparisonProjection(raw []byte) (comparisonProjection, error) {
	var projection comparisonProjection
	if json.Unmarshal(raw, &projection) != nil || projection.Records == nil || projection.Gaps == nil ||
		(projection.SchemaVersion != PreviewSchema && projection.SchemaVersion != ContentPreviewSchema) {
		return comparisonProjection{}, ErrComparisonStore
	}
	for _, row := range projection.Records {
		if (projection.SchemaVersion == PreviewSchema && row.Content != (ContentEvidence{})) || !row.Content.validFor(row.Kind) {
			return comparisonProjection{}, ErrComparisonStore
		}
	}
	return projection, nil
}

func loadComparisonRefs(ctx context.Context, tx *sql.Tx, sourceID string, receipt ComparisonReceipt) (map[Ref]string, error) {
	// Restrict the crosswalk to the two exact observations, regardless of how
	// many other source records or revisions have been retained.
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT r.record_kind,r.external_id,r.local_id
		FROM projects.planning_comparisons c
		CROSS JOIN LATERAL jsonb_to_recordset(c.projection->'records') item(kind text, id text)
		JOIN projects.planning_comparison_refs r ON r.source_id=c.source_id AND r.record_kind=item.kind AND r.external_id=item.id
		WHERE c.source_id=$1 AND c.comparison_id IN ($2,NULLIF($3,'')::uuid)
	`, sourceID, receipt.ID, receipt.PreviousID)
	if err != nil {
		return nil, comparisonStoreError(ctx, "read scoped comparison references", err)
	}
	defer rows.Close()
	mapping := make(map[Ref]string)
	for rows.Next() {
		var ref Ref
		var id string
		if err := rows.Scan(&ref.Kind, &ref.ID, &id); err != nil {
			return nil, comparisonStoreError(ctx, "decode comparison reference", err)
		}
		mapping[ref] = id
	}
	if err := rows.Err(); err != nil {
		return nil, comparisonStoreError(ctx, "finish comparison references", err)
	}
	return mapping, nil
}

func compareObservations(current, previous comparisonProjection, mapping map[Ref]string) ([]ComparisonChange, []ComparisonContent, error) {
	before := make(map[Ref]comparisonProjectionRecord, len(previous.Records))
	for _, row := range previous.Records {
		before[row.Ref] = row
	}
	changes := []ComparisonChange{}
	content := []ComparisonContent{}
	now := make(map[Ref]comparisonProjectionRecord, len(current.Records))
	for _, row := range current.Records {
		now[row.Ref] = row
		older, observed := before[row.Ref]
		id := mapping[row.Ref]
		if previous.Records != nil {
			switch {
			case !observed:
				changes = append(changes, ComparisonChange{row.Ref, id, ComparisonNowObserved})
			case !reflect.DeepEqual(row.Item, older.Item) || !reflect.DeepEqual(row.Links, older.Links):
				changes = append(changes, ComparisonChange{row.Ref, id, ComparisonEvidenceChanged})
			}
		}
		if fields := compareContent(row.Ref, id, older, row); fields != nil {
			content = append(content, *fields)
		}
	}
	for _, row := range previous.Records {
		if _, present := now[row.Ref]; present {
			continue
		}
		kind := ComparisonNotObserved
		if observedAbsence(row, current.Inventory, now) {
			kind = ComparisonAbsent
		}
		id := mapping[row.Ref]
		if id == "" {
			return nil, nil, ErrComparisonStore
		}
		changes = append(changes, ComparisonChange{row.Ref, id, kind})
		if fields := compareContent(row.Ref, id, row, comparisonProjectionRecord{}); fields != nil {
			content = append(content, *fields)
		}
	}
	slices.SortFunc(changes, func(a, b ComparisonChange) int { return compareRef(a.Record, b.Record) })
	slices.SortFunc(content, func(a, b ComparisonContent) int { return compareRef(a.Record, b.Record) })
	return changes, content, nil
}

func observedAbsence(row comparisonProjectionRecord, inventory string, current map[Ref]comparisonProjectionRecord) bool {
	if row.Kind == "comment" || row.Kind == "card_move" {
		// Project inventory coverage cannot speak for an individual history.
		return row.Parent != nil && current[*row.Parent].History == "complete"
	}
	return inventory == "complete"
}

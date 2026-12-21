package knowledge

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
)

// Four worst-case eligible documents fit in one bounded operator pipe frame.
const SearchOperatorPageSize = 4

type SearchOperatorEntry struct {
	Request NotesSearchPublicationRequest
	Body    NotesSearchPublicationBody
}

type SearchOperatorPage struct {
	Generation int64
	Entries    []SearchOperatorEntry
	More       bool
}

// ReadSearchOperatorPage serves the local Core owner using a protected source
// binding. A page reconciles the selected key range against exact current Core
// custody. Tombstones and ineligible objects carry identity only. Withdrawal
// under an old binding needs no current root or document and sends no text.
func (s *Service) ReadSearchOperatorPage(ctx context.Context, target NotesSearchAdmissionTarget,
	rootID, objectID, after string, withdraw bool,
) (SearchOperatorPage, error) {
	if !boxregistry.IsBoxRef("box:"+target.BoxID) || !validNotesSearchCandidateID(ids.ScopePrefix, target.ScopeID) ||
		!validNotesSearchCandidateID(ids.ProjectPrefix, target.ProjectID) ||
		!validNotesSearchCandidateID(ids.NotesSourceRootPrefix, rootID) ||
		(objectID != "" && (after != "" || !validNotesSearchCandidateID(ids.KnowledgeObjectPrefix, objectID))) ||
		(after != "" && !validNotesSearchCandidateID(ids.KnowledgeObjectPrefix, after)) {
		return SearchOperatorPage{}, ErrInvalid
	}
	if s == nil || s.store.db == nil {
		return SearchOperatorPage{}, ErrNotesSearchPublicationUnavailable
	}
	conn, err := s.store.db.Conn(ctx)
	if err != nil {
		return SearchOperatorPage{}, notesSearchPublicationFailure(ctx, err)
	}
	defer conn.Close()
	// Both modes take the same root lock before opening their snapshot. A
	// slower observation cannot be given a later generation than a newer one.
	const lock = "hashtextextended('loom.search.source:'||$1::text,0)"
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock("+lock+")", rootID); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return SearchOperatorPage{}, notesSearchPublicationFailure(ctx, err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, err := conn.ExecContext(cleanup, "SELECT pg_advisory_unlock("+lock+")", rootID); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	snapshot := func(generation int64) (SearchOperatorPage, error) {
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return SearchOperatorPage{}, err
		}
		defer tx.Rollback()
		if generation == 0 {
			// The full transaction ID orders observations from this Core lineage.
			if err := tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint").Scan(&generation); err != nil {
				return SearchOperatorPage{}, err
			}
		}
		page, err := readSearchOperatorPageTx(ctx, tx, target, rootID, objectID, after, withdraw, generation)
		if err != nil {
			return SearchOperatorPage{}, err
		}
		return page, tx.Commit()
	}
	page, err := snapshot(0)
	if err == nil && !(withdraw && objectID != "") {
		current, recheck := snapshot(page.Generation)
		if recheck != nil {
			err = recheck
		} else if page.More != current.More || !slices.EqualFunc(page.Entries, current.Entries, sameSearchOperatorEntry) {
			err = ErrNotesSearchPublicationIneligible
		}
	}
	if err == nil {
		return page, nil
	}
	if errors.Is(err, ErrNotesSearchPublicationDenied) || errors.Is(err, ErrNotesSearchPublicationIneligible) {
		return SearchOperatorPage{}, err
	}
	return SearchOperatorPage{}, notesSearchPublicationFailure(ctx, err)
}

func readSearchOperatorPageTx(ctx context.Context, tx *sql.Tx, target NotesSearchAdmissionTarget,
	rootID, objectID, after string, withdraw bool, generation int64,
) (SearchOperatorPage, error) {
	page := SearchOperatorPage{Generation: generation}
	var keys []string
	if withdraw && objectID != "" {
		keys = []string{objectID}
	} else {
		allowed, err := ProfileNotesSearchRootAllowed(ctx, tx, target, rootID)
		if err != nil {
			return page, err
		}
		if !allowed {
			if withdraw {
				return page, nil // Writer can still remove entries for the old binding.
			}
			return page, ErrNotesSearchPublicationDenied
		}
		if objectID != "" {
			keys = []string{objectID}
		} else {
			keys, err = searchOperatorKeys(ctx, tx, target.ProjectID, rootID, after)
			if err != nil {
				return page, err
			}
			if len(keys) > SearchOperatorPageSize {
				page.More, keys = true, keys[:SearchOperatorPageSize]
			}
		}
	}
	for _, key := range keys {
		input := NotesSearchPublicationRequest{Target: target, Generation: generation, Source: NotesSearchCandidate{
			NotesSourceRootID: rootID, KnowledgeObjectID: key,
		}}
		entry := SearchOperatorEntry{Request: input}
		if !withdraw {
			current, body, err := readSearchOperatorObjectTx(ctx, tx, input)
			switch {
			case err == nil:
				entry = SearchOperatorEntry{Request: current, Body: body}
			case objectID != "" || !errors.Is(err, ErrNotesSearchPublicationIneligible):
				return page, err
			}
		}
		page.Entries = append(page.Entries, entry)
	}
	return page, nil
}

func searchOperatorKeys(ctx context.Context, tx *sql.Tx, projectID, rootID, after string) ([]string, error) {
	// Knowledge keeps managed removals as rows under their original root.
	// Include them and other now-ineligible keys to fence older publications.
	rows, err := tx.QueryContext(ctx, `SELECT knowledge_object_id FROM knowledge.knowledge_objects
		WHERE project_id=$1 AND notes_source_root_id=$2 AND knowledge_object_id COLLATE "C">$3
		ORDER BY knowledge_object_id COLLATE "C" LIMIT $4`, projectID, rootID, after, SearchOperatorPageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		keys = append(keys, id)
	}
	return keys, rows.Err()
}

func readSearchOperatorObjectTx(ctx context.Context, tx *sql.Tx, in NotesSearchPublicationRequest) (NotesSearchPublicationRequest, NotesSearchPublicationBody, error) {
	err := tx.QueryRowContext(ctx, `
		SELECT ko.lexical_version_id, ko.source_revision, ko.source_hash, o.object_id
		FROM knowledge.knowledge_objects ko
		JOIN objects.objects o ON o.object_id=ko.metadata#>>'{synced_object,object_id}'
		WHERE ko.knowledge_object_id=$1 AND ko.notes_source_root_id=$2 AND ko.project_id=$3
		  AND o.home_scope_id=$4 AND ko.storage_entry_id IS NULL
		  AND ko.deleted_at IS NULL AND ko.lexical_version_id IS NOT NULL
	`, in.Source.KnowledgeObjectID, in.Source.NotesSourceRootID, in.Target.ProjectID, in.Target.ScopeID).
		Scan(&in.Source.KnowledgeObjectVersionID, &in.Source.SourceRevision, &in.Source.SourceHash, &in.FileID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotesSearchPublicationIneligible
	}
	if err != nil {
		return in, NotesSearchPublicationBody{}, err
	}
	body, err := readNotesSearchPublicationTx(ctx, tx, in)
	return in, body, err
}

func sameSearchOperatorEntry(a, b SearchOperatorEntry) bool {
	return a.Request == b.Request && a.Body.Title == b.Body.Title && a.Body.RelativePath == b.Body.RelativePath &&
		slices.Equal(a.Body.Chunks, b.Body.Chunks)
}

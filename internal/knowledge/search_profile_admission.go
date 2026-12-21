package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

// ProfileNotesSearchRootAllowed checks the exact active project root under
// the caller's existing project and Box authorization transaction.
func ProfileNotesSearchRootAllowed(ctx context.Context, tx *sql.Tx, target NotesSearchAdmissionTarget, rootID string) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM knowledge.notes_source_roots r
			JOIN nodes.nodes n ON n.node_id=r.node_id AND n.node_key=r.node_key
			JOIN projects.projects p ON p.project_id=r.project_id
			JOIN scopes.scopes s ON s.scope_id=p.project_scope_id
			WHERE r.notes_source_root_id=$1 AND r.project_id=$2 AND p.project_scope_id=$3
			AND p.metadata->>'home_box_id'=$4
			AND r.root_kind IN ('project_notes','project_material')
			AND r.status='active' AND n.status='active' AND p.status='active'
			AND s.status='active' AND s.scope_type='project'
		)
	`, rootID, target.ProjectID, target.ScopeID, target.BoxID).Scan(&allowed)
	return allowed, err
}

// AdmitProfileRankedNotes checks ranked passages inside the live project
// authorization transaction. checkFile must verify the exact current managed
// file against the same actor and scope. No response may escape a failed tx.
func AdmitProfileRankedNotes(ctx context.Context, tx *sql.Tx, target NotesSearchAdmissionTarget,
	candidates []RankedNotesSearchCandidate, checkFile func(id, revision, hash string) (bool, error),
) (NotesSearchAdmissionPage, error) {
	if checkFile == nil || target.ProjectID == "" || len(candidates) > MaxNotesSearchAdmissionCandidates {
		return NotesSearchAdmissionPage{}, invalid("ranked Notes admission requires a bounded project read with file authority")
	}
	proposals := slices.DeleteFunc(rankedNotesSearchProposals(candidates), func(p notesSearchAdmissionProposal) bool {
		return !p.valid()
	})
	page := NotesSearchAdmissionPage{State: NotesSearchAdmissionChecked, Hits: []NotesSearchAdmissionHit{}}
	if len(proposals) == 0 {
		return page, ctx.Err()
	}
	payload, err := json.Marshal(proposals)
	if err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	hits, err := readNotesSearchAdmissionHits(ctx, tx, target, string(payload), true, false, checkFile)
	if err != nil {
		return NotesSearchAdmissionPage{}, err
	}
	page.Hits = hits
	return page, ctx.Err()
}

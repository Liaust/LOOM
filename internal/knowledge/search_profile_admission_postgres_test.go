package knowledge

import (
	"database/sql"
	"testing"

	"loom.local/loom/internal/ids"
)

func projectSearchAdmissionFixture(t *testing.T) *searchAdmissionFixture {
	t.Helper()
	f := newSearchAdmissionFixture(t)
	return useProjectSearchScope(f)
}

func useProjectSearchScope(f *searchAdmissionFixture) *searchAdmissionFixture {
	f.target.ProjectID = ids.NewProjectID()
	f.exec(`UPDATE scopes.scopes SET scope_type='project', scope_key='project:admission-notes' WHERE scope_id=$1`, f.target.ScopeID)
	f.exec(`INSERT INTO projects.projects(project_id,project_scope_id,slug,name,owner_actor_id,created_by_actor_id,status,metadata)
	        VALUES ($1,$2,'admission-notes','Admission Notes',$3,$3,'active',jsonb_build_object('home_box_id',$4::text))`,
		f.target.ProjectID, f.target.ScopeID, f.request.ActorID, f.target.BoxID)
	f.exec(`UPDATE knowledge.notes_source_roots SET root_kind='project_notes', project_id=$2 WHERE notes_source_root_id=$1`,
		f.ref.NotesSourceRootID, f.target.ProjectID)
	f.exec(`UPDATE knowledge.knowledge_objects SET project_id=$2 WHERE knowledge_object_id=$1`, f.ref.KnowledgeObjectID, f.target.ProjectID)
	return f
}

func TestProfileRankedNotesCurrentFileAdmissionPostgres(t *testing.T) {
	f := projectSearchAdmissionFixture(t)
	current := RankedNotesSearchCandidate{NotesSearchCandidate: f.ref, PassageSHA256: textHashURI("synthetic current content")}
	invalid := current
	invalid.PassageSHA256 = textHashURI("body only in the replica")
	for _, trial := range []struct {
		name        string
		candidate   RankedNotesSearchCandidate
		grant       bool
		hits, calls int
	}{
		{"current revision", current, true, 1, 1},
		{"late file denial", current, false, 0, 1},
		{"invalid coverage witness", invalid, true, 0, 0},
		{"no coverage", RankedNotesSearchCandidate{}, true, 0, 0},
	} {
		t.Run(trial.name, func(t *testing.T) {
			tx, err := f.db.BeginTx(t.Context(), &sql.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if allowed, err := ProfileNotesSearchRootAllowed(t.Context(), tx, f.target, f.ref.NotesSourceRootID); err != nil || !allowed {
				t.Fatalf("project root allowed=%t (%v)", allowed, err)
			}
			calls := 0
			page, err := AdmitProfileRankedNotes(t.Context(), tx, f.target, []RankedNotesSearchCandidate{trial.candidate},
				func(id, revision, hash string) (bool, error) {
					calls++
					if id != f.fileID || revision != f.fileVersionID || hash != f.ref.SourceHash {
						t.Fatalf("authority saw an unexpected file identity")
					}
					return trial.grant, nil
				})
			if err != nil || page.State != NotesSearchAdmissionChecked || len(page.Hits) != trial.hits || calls != trial.calls {
				t.Fatalf("admission returned %+v and %d file checks (%v)", page, calls, err)
			}
			if trial.hits == 1 && (page.Hits[0].Reference != f.ref || page.Hits[0].Citation == nil) {
				t.Fatal("current result is missing its exact Core citation")
			}
		})
	}
}

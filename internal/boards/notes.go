package boards

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const noteColumns = `n.id,n.kind,n.text,n.author,coalesce(n.needs,''),coalesce(n.question_id,0),n.created_at`

const unanswered = `n.kind='question' AND NOT EXISTS (SELECT 1 FROM boards.notes resolved WHERE resolved.question_id=n.id)`

func scanNote(row scanner) (Note, int64, error) {
	var note Note
	var id, question int64
	err := row.Scan(&id, &note.Kind, &note.Text, &note.Author, &note.Needs, &question, &note.CreatedAt)
	prefix := byte('N')
	if note.Kind == "question" {
		prefix = 'Q'
	}
	note.ID = recordID(prefix, id)
	note.QuestionID = recordID('Q', question)
	return note, id, err
}

func currentQuestion(ctx context.Context, q querier, task int64) (*Note, int64, error) {
	note, id, err := scanNote(q.QueryRowContext(ctx, `SELECT `+noteColumns+` FROM boards.notes n
		WHERE n.task_id=$1 AND `+unanswered+` ORDER BY n.id DESC LIMIT 1`, task))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	return &note, id, err
}

func (s Service) AddNote(ctx context.Context, actor Actor, ref string, in NoteInput) (Mutation, error) {
	id, err := parseID(ref, 'T')
	if err != nil {
		return Mutation{}, err
	}
	if !textFits(in.Text, 16000) || !textFits(in.Needs, 120) {
		return Mutation{}, invalid("Notes support 16,000 bytes of text and a recipient up to 120 bytes.")
	}
	var expected int64
	switch in.Kind {
	case "answer", "withdraw":
		expected, err = parseID(in.QuestionID, 'Q')
		if err != nil {
			return Mutation{}, err
		}
	case "note", "question":
		if in.QuestionID != "" {
			return Mutation{}, invalid("Only an answer or withdrawal takes a question ID.")
		}
	default:
		return Mutation{}, invalid("Use note, question, answer or withdraw.")
	}
	if in.Kind != "withdraw" && strings.TrimSpace(in.Text) == "" {
		return Mutation{}, invalid("Supply note, question or answer text.")
	}
	in.Needs = strings.TrimSpace(in.Needs)
	if (in.Kind == "question") != (in.Needs != "") {
		return Mutation{}, invalid("Supply a needs label only for a new question.")
	}
	return s.mutate(ctx, actor, in.MutationRequest, "note:"+ref, in, func(tx *sql.Tx) (Mutation, error) {
		task, err := loadTask(ctx, tx, id, true)
		if err != nil {
			return Mutation{}, err
		}
		if in.Kind != "note" {
			active, currentID, err := currentQuestion(ctx, tx, id)
			if err != nil {
				return Mutation{}, err
			}
			if currentID != expected {
				conflict := &Error{Code: "work.question_conflict", Message: "This action does not match the outstanding question.",
					ID: ref, CurrentVersion: task.version, Hint: "Read the task and review its current question before retrying."}
				if active != nil {
					conflict.QuestionID = active.ID
				}
				return Mutation{}, conflict
			}
		}
		if err := checkVersion(ref, in.IfVersion, task.version, false); err != nil {
			return Mutation{}, err
		}
		var added int64
		err = tx.QueryRowContext(ctx, `INSERT INTO boards.notes(task_id,kind,text,author,needs,question_id)
			VALUES($1,$2,$3,$4,nullif($5,''),nullif($6::bigint,0)) RETURNING id`,
			id, in.Kind, in.Text, actor.Label, in.Needs, expected).Scan(&added)
		if err != nil {
			return Mutation{}, err
		}
		prefix := byte('N')
		if in.Kind == "question" {
			prefix = 'Q'
			expected = added
		}
		return Mutation{ID: recordID(prefix, added), QuestionID: recordID('Q', expected), Version: task.version,
			BoardID: recordID('B', task.boardID), Status: task.summary().Status}, nil
	})
}

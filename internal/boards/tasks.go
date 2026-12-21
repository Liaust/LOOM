package boards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const taskColumns = `t.id,t.board_id,t.version,t.title,t.body,t.assignee,coalesce(to_char(t.due_date,'YYYY-MM-DD'),''),
	to_json(t.tags),t.values,t.completed_at`

type taskRecord struct {
	id, boardID, version           int64
	title, body, assignee, dueDate string
	tags                           []string
	values                         map[string]json.RawMessage
	completed                      *time.Time
}

type scanner interface{ Scan(...any) error }

func (t *taskRecord) scan(row scanner, extras ...any) error {
	var tags, values []byte
	fields := []any{&t.id, &t.boardID, &t.version, &t.title, &t.body, &t.assignee, &t.dueDate, &tags, &values, &t.completed}
	if err := row.Scan(append(fields, extras...)...); err != nil {
		return err
	}
	if err := json.Unmarshal(tags, &t.tags); err != nil {
		return err
	}
	return json.Unmarshal(values, &t.values)
}

func (t taskRecord) summary() TaskSummary {
	status := "open"
	if t.completed != nil {
		status = "done"
	}
	return TaskSummary{ID: recordID('T', t.id), BoardID: recordID('B', t.boardID), Title: t.title,
		Assignee: t.assignee, DueDate: t.dueDate, Tags: t.tags, Version: t.version, Status: status}
}

func loadTask(ctx context.Context, q querier, id int64, lock bool) (taskRecord, error) {
	query := `SELECT ` + taskColumns + ` FROM boards.tasks t WHERE t.id=$1`
	if lock {
		query += " FOR NO KEY UPDATE"
	}
	var task taskRecord
	err := task.scan(q.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing(recordID('T', id))
	}
	return task, err
}

func (s Service) WriteTask(ctx context.Context, actor Actor, ref string, in TaskInput) (Mutation, error) {
	return s.writeTask(ctx, actor, ref, in, nil)
}

// CreateInboxTask uses the shared default board in the Inbox capture transaction.
func (s Service) CreateInboxTask(ctx context.Context, tx *sql.Tx, title, body string) (Mutation, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return Mutation{}, err
	}
	return s.writeTask(ctx, Actor{}, "", TaskInput{Title: &title, Body: raw}, tx)
}

func (s Service) writeTask(ctx context.Context, actor Actor, ref string, in TaskInput, tx *sql.Tx) (Mutation, error) {
	var id, dest int64
	var err error
	if ref != "" {
		id, err = parseID(ref, 'T')
		if err != nil {
			return Mutation{}, err
		}
	} else if in.Status != "" || in.IfVersion != 0 {
		return Mutation{}, invalid("A new task starts open with its own version.")
	}
	if in.BoardID != "" {
		dest, err = parseID(in.BoardID, 'B')
		if err != nil {
			return Mutation{}, err
		}
	}
	if in.Status != "" && in.Status != "open" && in.Status != "done" {
		return Mutation{}, invalid("Use open or done for status.")
	}
	apply := func(tx *sql.Tx) (Mutation, error) {
		task := taskRecord{tags: []string{}, values: map[string]json.RawMessage{}}
		var board boardRecord
		if id == 0 {
			board, err = loadBoard(ctx, tx, dest, true)
		} else {
			task, board, err = lockTaskHome(ctx, tx, id, dest)
		}
		if err != nil {
			return Mutation{}, err
		}
		moved := id != 0 && task.boardID != board.id
		statusOnly := in.Status != "" && in.BoardID == "" && in.Title == nil && in.Body == nil &&
			in.Assignee == nil && in.DueDate == nil && in.Tags == nil && len(in.Values) == 0
		if id != 0 {
			// A repeated desired state without unrelated edits changes nothing.
			// An explicit stale version still detects an intervening update.
			if err := checkVersion(ref, in.IfVersion, task.version, !statusOnly); err != nil {
				return Mutation{}, err
			}
			if statusOnly && task.summary().Status == in.Status {
				return taskResult(task), nil
			}
		}
		if board.filed && (id == 0 || moved || in.Status == "open" && task.completed != nil) {
			return Mutation{}, &Error{Code: "work.board_filed", Message: "Restore the board before adding or reopening tasks.",
				ID: recordID('B', board.id)}
		}
		if id == 0 || in.Title != nil {
			task.title, err = titleInput(in.Title)
			if err != nil {
				return Mutation{}, err
			}
		}
		if in.Body != nil {
			task.body, err = optionalText(in.Body, 32000, "body")
			if err != nil {
				return Mutation{}, err
			}
		}
		if in.Assignee != nil {
			task.assignee, err = optionalText(in.Assignee, 120, "assignee")
			if err != nil {
				return Mutation{}, err
			}
			task.assignee = strings.TrimSpace(task.assignee)
		}
		if in.DueDate != nil {
			task.dueDate, err = optionalText(in.DueDate, 10, "due_date")
			if err != nil || task.dueDate != "" && !validDate(task.dueDate) {
				return Mutation{}, invalid("Use YYYY-MM-DD or null for due_date.")
			}
		}
		if in.Tags != nil {
			task.tags, err = tagsInput(in.Tags)
			if err != nil {
				return Mutation{}, err
			}
		}
		if err := applyValues(task.values, in.Values, board.fields, recordID('B', board.id)); err != nil {
			return Mutation{}, err
		}
		if moved {
			if err := validateMove(task, board); err != nil {
				return Mutation{}, err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM boards.links WHERE source_board=$1 AND target_task=$2`, board.id, id)
			if err != nil {
				return Mutation{}, err
			}
		}
		task.boardID = board.id
		tags, _ := json.Marshal(task.tags)
		values, _ := json.Marshal(task.values)
		if id == 0 {
			err = tx.QueryRowContext(ctx, `INSERT INTO boards.tasks(board_id,title,body,assignee,due_date,tags,values)
				VALUES($1,$2,$3,$4,nullif($5,'')::date,ARRAY(SELECT jsonb_array_elements_text($6::jsonb)),$7)
				RETURNING id,version`, task.boardID, task.title, task.body, task.assignee, task.dueDate, string(tags), string(values)).Scan(&task.id, &task.version)
		} else {
			err = tx.QueryRowContext(ctx, `UPDATE boards.tasks SET board_id=$2,title=$3,body=$4,assignee=$5,
				due_date=nullif($6,'')::date,tags=ARRAY(SELECT jsonb_array_elements_text($7::jsonb)),values=$8,
				completed_at=CASE $9 WHEN 'open' THEN NULL WHEN 'done' THEN coalesce(completed_at,now()) ELSE completed_at END,
				version=version+1,updated_at=now() WHERE id=$1 RETURNING version,completed_at`,
				id, task.boardID, task.title, task.body, task.assignee, task.dueDate, string(tags), string(values), in.Status).Scan(&task.version, &task.completed)
		}
		return taskResult(task), err
	}
	if tx != nil {
		return apply(tx)
	}
	return s.mutate(ctx, actor, in.MutationRequest, "task:"+ref, in, apply)
}

func taskResult(task taskRecord) Mutation {
	summary := task.summary()
	return Mutation{ID: summary.ID, Version: summary.Version, BoardID: summary.BoardID, Status: summary.Status}
}

// Lock both boards in ID order, then lock the task. Re-read the home once
// locked, since a move could have committed after the first lookup.
func lockTaskHome(ctx context.Context, tx *sql.Tx, id, dest int64) (taskRecord, boardRecord, error) {
	var home int64
	var board boardRecord
	err := tx.QueryRowContext(ctx, `SELECT board_id FROM boards.tasks WHERE id=$1`, id).Scan(&home)
	if errors.Is(err, sql.ErrNoRows) {
		err = missing(recordID('T', id))
	}
	if err != nil {
		return taskRecord{}, board, err
	}
	if dest == 0 {
		dest = home
	}
	locks := []int64{home}
	if home != dest {
		locks = append(locks, dest)
	}
	slices.Sort(locks)
	for _, id := range locks {
		b, err := loadBoard(ctx, tx, id, true)
		if err != nil {
			return taskRecord{}, board, err
		}
		if id == dest {
			board = b
		}
	}
	task, err := loadTask(ctx, tx, id, true)
	if err == nil && task.boardID != home {
		err = &Error{Code: "work.conflict", Message: "The task moved while this edit was being applied.",
			ID: recordID('T', id), CurrentVersion: task.version, Hint: "Read the task and retry with its current version."}
	}
	return task, board, err
}

func validateMove(task taskRecord, board boardRecord) error {
	var keys []string
	boardID := recordID('B', board.id)
	for key, value := range task.values {
		if validateValue(key, value, board.fields[key], boardID) != nil {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	return &Error{Code: "work.incompatible_move", Message: "Some task values do not fit the destination board.",
		ID: recordID('T', task.id), Keys: keys, Hint: "Clear or remap these values, then move again."}
}

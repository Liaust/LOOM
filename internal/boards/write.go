package boards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"loom.local/loom/internal/idempotency"
)

type change func(*sql.Tx) (Mutation, error)

func (s Service) mutate(ctx context.Context, actor Actor, request MutationRequest, operation string, input any, apply change) (Mutation, error) {
	if actor.Principal == "" {
		return Mutation{}, &Error{Code: "work.access_denied", Message: "Shared work access is required."}
	}
	if request.IfVersion < 0 || (request.RequestID != "" && !requestID.MatchString(request.RequestID)) {
		return Mutation{}, invalid("Use a positive version and a request ID of up to 120 letters, digits, underscores or hyphens.")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Mutation{}, err
	}
	defer tx.Rollback()
	if request.RequestID != "" {
		fingerprint, err := idempotency.RequestHash([]any{operation, input})
		if err != nil {
			return Mutation{}, err
		}
		row, err := tx.ExecContext(ctx, `
			INSERT INTO boards.receipts (client,request_id,fingerprint) VALUES ($1,$2,$3)
			ON CONFLICT (client,request_id) DO NOTHING`, actor.Principal, request.RequestID, fingerprint)
		if err != nil {
			return Mutation{}, err
		}
		n, err := row.RowsAffected()
		if err != nil {
			return Mutation{}, err
		}
		if n == 0 {
			var saved string
			var raw []byte
			err := tx.QueryRowContext(ctx, `SELECT fingerprint,result FROM boards.receipts WHERE client=$1 AND request_id=$2`,
				actor.Principal, request.RequestID).Scan(&saved, &raw)
			if err != nil {
				return Mutation{}, err
			}
			if saved != fingerprint {
				return Mutation{}, &Error{Code: "work.request_conflict", Message: "This request ID belongs to another write."}
			}
			var result Mutation
			err = json.Unmarshal(raw, &result)
			return result, err
		}
	}
	result, err := apply(tx)
	if err != nil {
		return Mutation{}, err
	}
	if request.RequestID != "" {
		raw, err := json.Marshal(result)
		if err != nil {
			return Mutation{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE boards.receipts SET result=$3 WHERE client=$1 AND request_id=$2`,
			actor.Principal, request.RequestID, string(raw))
		if err != nil {
			return Mutation{}, err
		}
	}
	return result, tx.Commit()
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type boardRecord struct {
	id, version    int64
	title, purpose string
	tags           []string
	fields         map[string]Field
	inbox, filed   bool
}

func loadBoard(ctx context.Context, q querier, ref int64, lock bool) (boardRecord, error) {
	query := `SELECT id,version,title,purpose,to_json(tags),fields,inbox,filed_at IS NOT NULL FROM boards.boards`
	if ref == 0 {
		query += " WHERE inbox"
	} else {
		query += " WHERE id=$1"
	}
	var args []any
	if ref != 0 {
		args = append(args, ref)
	}
	if lock {
		query += " FOR NO KEY UPDATE"
	}
	var board boardRecord
	var tags, fields []byte
	err := q.QueryRowContext(ctx, query, args...).Scan(&board.id, &board.version, &board.title, &board.purpose, &tags, &fields, &board.inbox, &board.filed)
	if errors.Is(err, sql.ErrNoRows) {
		return board, missing(recordID('B', ref))
	}
	if err != nil {
		return board, err
	}
	if err := json.Unmarshal(tags, &board.tags); err != nil {
		return board, err
	}
	err = json.Unmarshal(fields, &board.fields)
	return board, err
}

func (s Service) WriteBoard(ctx context.Context, actor Actor, ref string, in BoardInput) (Mutation, error) {
	var id int64
	if ref != "" {
		var err error
		id, err = parseID(ref, 'B')
		if err != nil {
			return Mutation{}, err
		}
	} else if in.IfVersion != 0 || in.Filed != nil {
		return Mutation{}, invalid("Create an active board with a title before filing it.")
	}
	return s.mutate(ctx, actor, in.MutationRequest, "board:"+ref, in, func(tx *sql.Tx) (Mutation, error) {
		board := boardRecord{tags: []string{}, fields: map[string]Field{}}
		var err error
		if id != 0 {
			board, err = loadBoard(ctx, tx, id, true)
			if err != nil {
				return Mutation{}, err
			}
			if err := checkVersion(ref, in.IfVersion, board.version, true); err != nil {
				return Mutation{}, err
			}
		}
		if id == 0 || in.Title != nil {
			board.title, err = titleInput(in.Title)
			if err != nil {
				return Mutation{}, err
			}
		}
		if in.Purpose != nil {
			board.purpose, err = optionalText(in.Purpose, 2000, "purpose")
			if err != nil {
				return Mutation{}, err
			}
		}
		if in.Tags != nil {
			board.tags, err = tagsInput(in.Tags)
			if err != nil {
				return Mutation{}, err
			}
		}
		if in.Filed != nil && *in.Filed && !board.filed {
			if board.inbox {
				return Mutation{}, invalid("The shared Inbox cannot be filed.")
			}
			var open bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM boards.tasks WHERE board_id=$1 AND completed_at IS NULL)`, id).Scan(&open); err != nil {
				return Mutation{}, err
			}
			if open {
				return Mutation{}, &Error{Code: "work.board_has_open_tasks", Message: "Complete or move the open tasks before filing this board.", ID: ref}
			}
		}
		if in.Filed != nil {
			board.filed = *in.Filed
		}
		// Changing a populated field's type also changes its meaning, even
		// if the same JSON representation happens to validate in the new type.
		changedTypes := map[string]bool{}
		for key, field := range in.Fields {
			if old, exists := board.fields[key]; exists && (field == nil || field.Type != old.Type) {
				changedTypes[key] = true
			}
		}
		if err := mergeFields(board.fields, in.Fields); err != nil {
			return Mutation{}, err
		}
		if id != 0 && len(in.Fields) != 0 {
			if err := checkPopulatedFields(ctx, tx, board, in.Fields, changedTypes); err != nil {
				return Mutation{}, err
			}
		}
		tags, _ := json.Marshal(board.tags)
		fields, _ := json.Marshal(board.fields)
		if id == 0 {
			err = tx.QueryRowContext(ctx, `INSERT INTO boards.boards(title,purpose,tags,fields)
				VALUES($1,$2,ARRAY(SELECT jsonb_array_elements_text($3::jsonb)),$4) RETURNING id,version`,
				board.title, board.purpose, string(tags), string(fields)).Scan(&id, &board.version)
		} else {
			err = tx.QueryRowContext(ctx, `UPDATE boards.boards SET title=$2,purpose=$3,
				tags=ARRAY(SELECT jsonb_array_elements_text($4::jsonb)),fields=$5,
				filed_at=CASE WHEN $6 THEN coalesce(filed_at,now()) ELSE NULL END,
				version=version+1,updated_at=now() WHERE id=$1 RETURNING version`,
				id, board.title, board.purpose, string(tags), string(fields), board.filed).Scan(&board.version)
		}
		return Mutation{ID: recordID('B', id), Version: board.version}, err
	})
}

func checkPopulatedFields(ctx context.Context, tx *sql.Tx, board boardRecord, patch map[string]*Field, changedTypes map[string]bool) error {
	keys := make([]string, 0, len(patch))
	for key := range patch {
		keys = append(keys, key)
	}
	rawKeys, _ := json.Marshal(keys)
	rows, err := tx.QueryContext(ctx, `SELECT id,values FROM boards.tasks WHERE board_id=$1
		AND values ?| ARRAY(SELECT jsonb_array_elements_text($2::jsonb)) ORDER BY id`, board.id, string(rawKeys))
	if err != nil {
		return err
	}
	defer rows.Close()
	conflict := &Error{Code: "work.field_in_use", Message: "This definition change would invalidate populated values.",
		ID: recordID('B', board.id), Hint: "Clear or remap the affected task values before changing the definition."}
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var values map[string]json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			return err
		}
		bad := false
		for key, value := range values {
			if _, changed := patch[key]; changed && (changedTypes[key] || validateValue(key, value, board.fields[key], conflict.ID) != nil) {
				bad = true
				if !slices.Contains(conflict.Keys, key) {
					conflict.Keys = append(conflict.Keys, key)
				}
			}
		}
		if bad {
			conflict.Count++
			if len(conflict.Examples) < 5 {
				conflict.Examples = append(conflict.Examples, recordID('T', id))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if conflict.Count != 0 {
		slices.Sort(conflict.Keys)
		return conflict
	}
	return nil
}

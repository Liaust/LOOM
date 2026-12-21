package boards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"

	"loom.local/loom/internal/idempotency"
)

type linkSource struct {
	board, task int64
}

func parseSource(ref string) (linkSource, error) {
	if strings.HasPrefix(ref, "B") {
		id, err := parseID(ref, 'B')
		return linkSource{board: id}, err
	}
	id, err := parseID(ref, 'T')
	return linkSource{task: id}, err
}

func (src linkSource) exists(ctx context.Context, q querier, ref string) error {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM boards.boards WHERE id=$1)
		OR EXISTS (SELECT 1 FROM boards.tasks WHERE id=$2)`, src.board, src.task).Scan(&exists)
	if err == nil && !exists {
		return missing(ref)
	}
	return err
}

func (s Service) AddLink(ctx context.Context, actor Actor, ref string, in LinkInput) (Mutation, error) {
	source, err := parseSource(ref)
	if err != nil {
		return Mutation{}, err
	}
	if in.IfVersion != 0 || !textFits(in.Label, 160) {
		return Mutation{}, invalid("Links accept a label up to 160 bytes and do not replace a record version.")
	}
	var board, task int64
	var key, file string
	count := 0
	if in.BoardID != "" {
		count++
		board, err = parseID(in.BoardID, 'B')
		if err != nil {
			return Mutation{}, err
		}
	}
	if in.TaskID != "" {
		count++
		task, err = parseID(in.TaskID, 'T')
		if err != nil {
			return Mutation{}, err
		}
	}
	if in.File != nil {
		count++
		f := in.File
		if !textFits(f.ID, 160) || !textFits(f.Path, 4096) || !textFits(f.Root, 160) || !textFits(f.Host, 255) ||
			!validFilePointer(*f) {
			return Mutation{}, invalid("Supply a file ID or a path bound to a root or calling host.")
		}
		identity := *f
		if f.ID != "" {
			identity = FileRef{ID: f.ID}
		}
		key, err = idempotency.RequestHash(identity)
		if err != nil {
			return Mutation{}, err
		}
		raw, _ := json.Marshal(f)
		file = string(raw)
	}
	if in.URL != "" {
		count++
		target, err := url.Parse(in.URL)
		if err != nil || !textFits(in.URL, 2048) || target.Hostname() == "" || target.User != nil ||
			(target.Scheme != "https" && target.Scheme != "http") {
			return Mutation{}, invalid("Supply a complete HTTP or HTTPS URL without embedded credentials.")
		}
	}
	if count != 1 {
		return Mutation{}, invalid("Supply exactly one board, task, file or URL target.")
	}
	if source.board != 0 && board == 0 && task == 0 {
		return Mutation{}, invalid("A board reference must target a board or task.")
	}
	if board != 0 && board == source.board || task != 0 && task == source.task {
		return Mutation{}, invalid("A record cannot link to itself.")
	}
	return s.mutate(ctx, actor, in.MutationRequest, "link:"+ref, in, func(tx *sql.Tx) (Mutation, error) {
		if err := source.exists(ctx, tx, ref); err != nil {
			return Mutation{}, err
		}
		if board != 0 {
			if err := (linkSource{board: board}).exists(ctx, tx, in.BoardID); err != nil {
				return Mutation{}, err
			}
		}
		if task != 0 {
			if source.board != 0 {
				// Serialize the redundant-reference check with a concurrent move.
				var home int64
				err := tx.QueryRowContext(ctx, `SELECT board_id FROM boards.tasks WHERE id=$1 FOR NO KEY UPDATE`, task).Scan(&home)
				if errors.Is(err, sql.ErrNoRows) {
					return Mutation{}, missing(in.TaskID)
				}
				if err != nil {
					return Mutation{}, err
				}
				if home == source.board {
					return Mutation{}, invalid("That board already owns the task.")
				}
			} else if err := (linkSource{task: task}).exists(ctx, tx, in.TaskID); err != nil {
				return Mutation{}, err
			}
		}
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO boards.links(source_board,source_task,target_board,target_task,target_file,file_key,target_url,label)
			VALUES (nullif($1::bigint,0),nullif($2::bigint,0),nullif($3::bigint,0),nullif($4::bigint,0),nullif($5,'')::jsonb,nullif($6,''),nullif($7,''),$8)
			ON CONFLICT (source_board,source_task,target_board,target_task,file_key,target_url)
			DO UPDATE SET label=boards.links.label RETURNING id`,
			source.board, source.task, board, task, file, key, in.URL, in.Label).Scan(&id)
		return Mutation{ID: recordID('L', id)}, err
	})
}

func validFilePointer(file FileRef) bool {
	if file.Path == "" {
		return file.ID != ""
	}
	if strings.ContainsAny(file.Path, "\x00\r\n") || path.Clean(file.Path) != file.Path {
		return false
	}
	if path.IsAbs(file.Path) {
		return file.Host != "" && file.Path != "/"
	}
	return file.Root != "" && file.Path != "." && file.Path != ".." && !strings.HasPrefix(file.Path, "../")
}

func (s Service) RemoveLink(ctx context.Context, actor Actor, ref, link string, request MutationRequest) (Mutation, error) {
	source, err := parseSource(ref)
	if err != nil {
		return Mutation{}, err
	}
	id, err := parseID(link, 'L')
	if err != nil {
		return Mutation{}, err
	}
	if request.IfVersion != 0 {
		return Mutation{}, invalid("Remove a reference using its exact link ID.")
	}
	return s.mutate(ctx, actor, request, "unlink:"+ref+":"+link, request, func(tx *sql.Tx) (Mutation, error) {
		result, err := tx.ExecContext(ctx, `DELETE FROM boards.links WHERE id=$1 AND (source_board=$2 OR source_task=$3)`, id, source.board, source.task)
		if err != nil {
			return Mutation{}, err
		}
		count, err := result.RowsAffected()
		if err == nil && count == 0 {
			err = missing(link)
		}
		return Mutation{ID: link}, err
	})
}

func scanLink(row scanner) (Link, int64, error) {
	var link Link
	var id, fromBoard, fromTask, toBoard, toTask, taskHome int64
	var file []byte
	err := row.Scan(&id, &link.Label, &fromBoard, &fromTask, &toBoard, &toTask, &taskHome, &link.TaskStatus, &file, &link.URL)
	if err != nil {
		return link, 0, err
	}
	if file != nil {
		if err := json.Unmarshal(file, &link.File); err != nil {
			return link, 0, err
		}
	}
	link.ID = recordID('L', id)
	link.SourceBoard, link.SourceTask = recordID('B', fromBoard), recordID('T', fromTask)
	link.BoardID, link.TaskID = recordID('B', toBoard), recordID('T', toTask)
	link.TaskBoardID = recordID('B', taskHome)
	return link, id, nil
}

package boards

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"

	"loom.local/loom/internal/idempotency"
)

const defaultLimit = 25

// A cursor contains the last sort key and the identity of the filtered query.
// Using the sort key lets a caller resume even if that record moved or changed.
type position struct {
	Filter string `json:"f"`
	Sort   string `json:"s,omitempty"`
	ID     int64  `json:"i"`
}

func pagination(limit int, cursor string, filter any) (int, position, error) {
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 1 || limit > 100 {
		return 0, position{}, invalid("Use a page size from 1 through 100.")
	}
	hash, err := idempotency.RequestHash(filter)
	if err != nil {
		return 0, position{}, err
	}
	pos := position{Filter: hash}
	if cursor != "" {
		if len(cursor) > 4096 {
			return 0, pos, invalid("The page cursor is invalid.")
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(raw, &pos) != nil || pos.Filter != hash || pos.ID < 1 || !textFits(pos.Sort, 300) {
			return 0, pos, invalid("Use a cursor returned for the same query and filters.")
		}
	}
	return limit, pos, nil
}

func nextCursor[T any](items []T, limit int, pos position) Page[T] {
	page := Page[T]{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		raw, _ := json.Marshal(pos)
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page
}

func (s Service) ListBoards(ctx context.Context, f BoardFilter) (Page[BoardSummary], error) {
	limit, cursor := f.Limit, f.Cursor
	f.Limit, f.Cursor = 0, ""
	if f.Filed == "" {
		f.Filed = "active"
	}
	if !textFits(f.Text, 300) || !textFits(f.Tag, 80) || (f.Filed != "active" && f.Filed != "filed" && f.Filed != "all") {
		return Page[BoardSummary]{}, invalid("Use a short text or tag filter and filed state active, filed or all.")
	}
	limit, pos, err := pagination(limit, cursor, f)
	if err != nil {
		return Page[BoardSummary]{}, err
	}
	rows, err := s.DB.QueryContext(ctx, `
		WITH visible AS (
			SELECT * FROM boards.boards b WHERE ($1='all' OR (b.filed_at IS NOT NULL)=($1='filed'))
			AND ($2='' OR $2=ANY(b.tags))
			AND ($3='' OR strpos(lower(b.title), lower($3))>0 OR strpos(lower(b.purpose), lower($3))>0)
			AND ($4::bigint=0 OR (b.title COLLATE "C",b.id)>($5 COLLATE "C",$4))
			ORDER BY b.title COLLATE "C",b.id LIMIT $6
		), counts AS (
			SELECT t.board_id, count(*) FILTER (WHERE completed_at IS NULL) AS open_count,
				count(*) FILTER (WHERE completed_at IS NOT NULL) AS done_count
			FROM boards.tasks t JOIN visible b ON b.id=t.board_id GROUP BY t.board_id
		)
		SELECT b.id,b.title,b.purpose,to_json(b.tags),b.inbox,b.filed_at IS NOT NULL,b.version,
			coalesce(c.open_count,0),coalesce(c.done_count,0)
		FROM visible b LEFT JOIN counts c ON c.board_id=b.id ORDER BY b.title COLLATE "C",b.id`,
		f.Filed, f.Tag, f.Text, pos.ID, pos.Sort, limit+1)
	if err != nil {
		return Page[BoardSummary]{}, err
	}
	defer rows.Close()
	items := []BoardSummary{}
	for rows.Next() {
		var row BoardSummary
		var id int64
		var tags []byte
		if err := rows.Scan(&id, &row.Title, &row.Purpose, &tags, &row.Inbox, &row.Filed, &row.Version, &row.OpenCount, &row.DoneCount); err != nil {
			return Page[BoardSummary]{}, err
		}
		if err := json.Unmarshal(tags, &row.Tags); err != nil {
			return Page[BoardSummary]{}, err
		}
		row.ID = recordID('B', id)
		items = append(items, row)
		if len(items) == limit {
			pos.ID, pos.Sort = id, row.Title
		}
	}
	return nextCursor(items, limit, pos), rows.Err()
}

func (s Service) ListTasks(ctx context.Context, f TaskFilter) (Page[TaskSummary], error) {
	limit, cursor := f.Limit, f.Cursor
	f.Limit, f.Cursor = 0, ""
	if f.Status == "" {
		f.Status = "open"
		if f.Needs != "" {
			f.Status = "all"
		}
	}
	if f.Status != "open" && f.Status != "done" && f.Status != "all" {
		return Page[TaskSummary]{}, invalid("Use open, done or all for status.")
	}
	if !textFits(f.Text, 300) || !textFits(f.Tag, 80) || !textFits(f.Needs, 120) || !textFits(f.Assignee, 120) ||
		(f.DueBefore != "" && !validDate(f.DueBefore)) {
		return Page[TaskSummary]{}, invalid("Use short filters and YYYY-MM-DD for due_before.")
	}
	if (f.IncludeRefs || f.Where != "") && f.BoardID == "" || f.IncludeRefs && f.Where != "" {
		return Page[TaskSummary]{}, invalid("References and home field filters each require an exact board. Use them separately.")
	}
	limit, pos, err := pagination(limit, cursor, f)
	if err != nil {
		return Page[TaskSummary]{}, err
	}
	if pos.Sort != "" && !validDate(pos.Sort) {
		return Page[TaskSummary]{}, invalid("The task page cursor is invalid.")
	}
	var home int64
	var fieldKey, fieldValue string
	var query querier = s.DB
	if f.BoardID != "" {
		home, err = parseID(f.BoardID, 'B')
		if err != nil {
			return Page[TaskSummary]{}, err
		}
		tx, err := s.readSnapshot(ctx)
		if err != nil {
			return Page[TaskSummary]{}, err
		}
		defer tx.Rollback()
		query = tx
		board, err := loadBoard(ctx, tx, home, false)
		if err != nil {
			return Page[TaskSummary]{}, err
		}
		if f.Where != "" {
			var value string
			var ok bool
			fieldKey, value, ok = strings.Cut(f.Where, "=")
			if !ok {
				return Page[TaskSummary]{}, invalid("Use key=value for where.")
			}
			field := board.fields[fieldKey]
			raw := json.RawMessage(value)
			if field.Type != "number" && field.Type != "boolean" {
				raw, _ = json.Marshal(value)
			}
			if err := validateValue(fieldKey, raw, field, f.BoardID); err != nil {
				return Page[TaskSummary]{}, err
			}
			fieldValue = string(raw)
		}
	}
	rows, err := query.QueryContext(ctx, `
		SELECT t.id,t.board_id,t.version,t.title,t.assignee,coalesce(to_char(t.due_date,'YYYY-MM-DD'),''),
			to_json(t.tags),t.completed_at IS NOT NULL,t.board_id<>$1 AND $1::bigint<>0
		FROM boards.tasks t
		WHERE ($1::bigint=0 OR t.board_id=$1 OR ($2 AND EXISTS (
			SELECT 1 FROM boards.links l WHERE l.source_board=$1 AND l.target_task=t.id)))
		AND ($1::bigint<>0 OR EXISTS (
			SELECT 1 FROM boards.boards b WHERE b.id=t.board_id AND b.filed_at IS NULL))
		AND ($3='all' OR (t.completed_at IS NULL)=($3='open'))
		AND ($4='' OR t.assignee=$4)
		AND ($5='' OR EXISTS (SELECT 1 FROM boards.notes n WHERE n.task_id=t.id AND n.needs=$5 AND `+unanswered+`))
		AND ($6='' OR t.due_date<nullif($6,'')::date)
		AND ($7='' OR $7=ANY(t.tags))
		AND ($8='' OR strpos(lower(t.title),lower($8))>0 OR strpos(lower(t.body),lower($8))>0 OR EXISTS (
			SELECT 1 FROM boards.notes n WHERE n.task_id=t.id AND strpos(lower(n.text),lower($8))>0))
		AND ($9='' OR t.values->$9::text=nullif($10,'')::jsonb)
		AND ($11::bigint=0 OR (t.due_date IS NULL,coalesce(t.due_date,'infinity'),t.id)>
			($12='',coalesce(nullif($12,'')::date,'infinity'),$11))
		ORDER BY t.due_date NULLS LAST,t.id LIMIT $13`,
		home, f.IncludeRefs, f.Status, f.Assignee, f.Needs, f.DueBefore, f.Tag, f.Text, fieldKey, fieldValue, pos.ID, pos.Sort, limit+1)
	if err != nil {
		return Page[TaskSummary]{}, err
	}
	defer rows.Close()
	items := []TaskSummary{}
	for rows.Next() {
		var task TaskSummary
		var id, board int64
		var tags []byte
		var done bool
		if err := rows.Scan(&id, &board, &task.Version, &task.Title, &task.Assignee, &task.DueDate, &tags, &done, &task.Referenced); err != nil {
			return Page[TaskSummary]{}, err
		}
		if err := json.Unmarshal(tags, &task.Tags); err != nil {
			return Page[TaskSummary]{}, err
		}
		task.ID, task.BoardID, task.Status = recordID('T', id), recordID('B', board), "open"
		if done {
			task.Status = "done"
		}
		items = append(items, task)
		if len(items) == limit {
			pos.ID, pos.Sort = id, task.DueDate
		}
	}
	return nextCursor(items, limit, pos), rows.Err()
}

func (s Service) readSnapshot(ctx context.Context) (*sql.Tx, error) {
	return s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

func (s Service) Board(ctx context.Context, ref string) (Board, error) {
	id, err := parseID(ref, 'B')
	if err != nil {
		return Board{}, err
	}
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return Board{}, err
	}
	defer tx.Rollback()
	row, err := loadBoard(ctx, tx, id, false)
	if err != nil {
		return Board{}, err
	}
	b := Board{BoardSummary: BoardSummary{ID: ref, Title: row.title, Purpose: row.purpose, Tags: row.tags,
		Inbox: row.inbox, Filed: row.filed, Version: row.version}, Fields: row.fields}
	err = tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE completed_at IS NULL),
		count(*) FILTER (WHERE completed_at IS NOT NULL) FROM boards.tasks WHERE board_id=$1`, id).Scan(&b.OpenCount, &b.DoneCount)
	if err != nil {
		return Board{}, err
	}
	links, backwards, err := detailLinks(ctx, tx, ref, linkSource{board: id})
	b.Links, b.Backlinks = links.Items, backwards.Items
	b.LinksNextCursor, b.BacklinksNextCursor = links.NextCursor, backwards.NextCursor
	return b, err
}

func (s Service) Task(ctx context.Context, ref, cursor string) (Task, error) {
	id, err := parseID(ref, 'T')
	if err != nil {
		return Task{}, err
	}
	tx, err := s.readSnapshot(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	row, err := loadTask(ctx, tx, id, false)
	if err != nil {
		return Task{}, err
	}
	t := Task{TaskSummary: row.summary(), Body: row.body, Values: row.values, CompletedAt: row.completed}
	t.Question, _, err = currentQuestion(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	notes, err := listNotes(ctx, tx, ref, id, 0, cursor)
	if err != nil {
		return Task{}, err
	}
	t.Notes, t.NotesNextCursor = notes.Items, notes.NextCursor
	links, backwards, err := detailLinks(ctx, tx, ref, linkSource{task: id})
	t.Links, t.Backlinks = links.Items, backwards.Items
	t.LinksNextCursor, t.BacklinksNextCursor = links.NextCursor, backwards.NextCursor
	return t, err
}

func (s Service) ListNotes(ctx context.Context, ref string, limit int, cursor string) (Page[Note], error) {
	id, err := parseID(ref, 'T')
	if err != nil {
		return Page[Note]{}, err
	}
	if err := (linkSource{task: id}).exists(ctx, s.DB, ref); err != nil {
		return Page[Note]{}, err
	}
	return listNotes(ctx, s.DB, ref, id, limit, cursor)
}

func listNotes(ctx context.Context, q querier, ref string, id int64, limit int, cursor string) (Page[Note], error) {
	limit, pos, err := pagination(limit, cursor, "notes:"+ref)
	if err != nil {
		return Page[Note]{}, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+noteColumns+` FROM boards.notes n
		WHERE n.task_id=$1 AND ($2::bigint=0 OR n.id<$2) ORDER BY n.id DESC LIMIT $3`, id, pos.ID, limit+1)
	if err != nil {
		return Page[Note]{}, err
	}
	defer rows.Close()
	items := []Note{}
	for rows.Next() {
		note, id, err := scanNote(rows)
		if err != nil {
			return Page[Note]{}, err
		}
		items = append(items, note)
		if len(items) == limit {
			pos.ID = id
		}
	}
	return nextCursor(items, limit, pos), rows.Err()
}

func (s Service) ListLinks(ctx context.Context, ref string, backlinks bool, limit int, cursor string) (Page[Link], error) {
	source, err := parseSource(ref)
	if err != nil {
		return Page[Link]{}, err
	}
	if err := source.exists(ctx, s.DB, ref); err != nil {
		return Page[Link]{}, err
	}
	return listLinks(ctx, s.DB, ref, source, backlinks, limit, cursor)
}

func detailLinks(ctx context.Context, q querier, ref string, source linkSource) (Page[Link], Page[Link], error) {
	links, err := listLinks(ctx, q, ref, source, false, 0, "")
	if err != nil {
		return Page[Link]{}, Page[Link]{}, err
	}
	backwards, err := listLinks(ctx, q, ref, source, true, 0, "")
	return links, backwards, err
}

func listLinks(ctx context.Context, q querier, ref string, source linkSource, backlinks bool, limit int, cursor string) (Page[Link], error) {
	direction := "source"
	if backlinks {
		direction = "target"
	}
	limit, pos, err := pagination(limit, cursor, "links:"+direction+":"+ref)
	if err != nil {
		return Page[Link]{}, err
	}
	filter := "l." + direction + "_board=$1 OR l." + direction + "_task=$2"
	rows, err := q.QueryContext(ctx, `SELECT l.id,l.label,coalesce(l.source_board,0),coalesce(l.source_task,0),
		coalesce(l.target_board,0),coalesce(l.target_task,0),coalesce(t.board_id,0),
		CASE WHEN t.id IS NULL THEN '' WHEN t.completed_at IS NULL THEN 'open' ELSE 'done' END,
		l.target_file,coalesce(l.target_url,'') FROM boards.links l LEFT JOIN boards.tasks t ON t.id=l.target_task
		WHERE (`+filter+`) AND l.id>$3 ORDER BY l.id LIMIT $4`, source.board, source.task, pos.ID, limit+1)
	if err != nil {
		return Page[Link]{}, err
	}
	defer rows.Close()
	items := []Link{}
	for rows.Next() {
		link, id, err := scanLink(rows)
		if err != nil {
			return Page[Link]{}, err
		}
		items = append(items, link)
		if len(items) == limit {
			pos.ID = id
		}
	}
	return nextCursor(items, limit, pos), rows.Err()
}

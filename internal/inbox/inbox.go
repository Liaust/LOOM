// Package inbox owns the Box-scoped capture timeline and confirmed filing links.
package inbox

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"loom.local/loom/internal/idempotency"
)

var (
	ErrInvalid  = errors.New("supply a valid Inbox message or filing result")
	ErrConflict = errors.New("this Inbox request ID belongs to another operation")
	ErrTarget   = errors.New("the previous Inbox link is unavailable")
	idPattern   = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
)

const Directory = "Documents/Inbox"

func ValidID(id string) bool { return idPattern.MatchString(id) }

type Capture struct {
	ID            string     `json:"id"`
	Root          string     `json:"root"`
	BoxID         string     `json:"box_id"`
	Content       string     `json:"content"`
	Uploads       []string   `json:"uploads"`
	TaskTitle     string     `json:"task_title,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	ShareTaskBody bool       `json:"share_task_body,omitempty"`
}

var inlineFile = regexp.MustCompile(`!\[[^\]\n]*\]\(inbox:([1-9][0-9]?)\)`)

// Older clients explicitly kept the message private. Only new task captures
// opt into copying the body; give each inline reference its original Box and message.
func (in Capture) TaskBody() string {
	if !in.ShareTaskBody {
		return ""
	}
	return inlineFile.ReplaceAllStringFunc(in.Content, func(token string) string {
		number := inlineFile.FindStringSubmatch(token)[1]
		n, _ := strconv.Atoi(number)
		if n > len(in.Uploads) {
			return token
		}
		return strings.TrimSuffix(token, number+")") + in.BoxID + "/" + in.ID + "/" + number + ")"
	})
}

func (in Capture) Validate() error {
	if in.SentAt != nil && in.SentAt.IsZero() || !ValidID(in.ID) || in.BoxID == "" || len(in.Content) > 32768 || len(in.TaskTitle) > 240 ||
		strings.ContainsRune(in.Content, 0) || strings.ContainsRune(in.TaskTitle, 0) ||
		len(in.Uploads) > 16 || (strings.TrimSpace(in.Content) == "" && len(in.Uploads) == 0 && strings.TrimSpace(in.TaskTitle) == "") {
		return ErrInvalid
	}
	if in.ShareTaskBody && (strings.TrimSpace(in.TaskTitle) == "" || len(in.TaskBody()) > 32000) {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, id := range in.Uploads {
		if !strings.HasPrefix(id, "desktop_upload_") || len(id) > 100 || seen[id] {
			return ErrInvalid
		}
		seen[id] = true
	}
	return nil
}

type File struct {
	Root     string `json:"root,omitempty"`
	Path     string `json:"path,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	Revision string `json:"revision,omitempty"`
}

type Attachment struct {
	Name string `json:"name"`
	File *File  `json:"file,omitempty"`
}

type Link struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Attachment *int   `json:"attachment,omitempty"`
	File       *File  `json:"file,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
}

type Filing struct {
	RequestID string `json:"request_id"`
	Replace   string `json:"replace,omitempty"`
	Keep      bool   `json:"keep,omitempty"`
	Link      Link   `json:"link"`
}

type Message struct {
	ID          string       `json:"id"`
	BoxID       string       `json:"box_id"`
	CreatedAt   time.Time    `json:"created_at"`
	Content     string       `json:"content"`
	Attachments []Attachment `json:"attachments"`
	Results     []Link       `json:"results"`
	Filed       bool         `json:"filed"`
}

type Page struct {
	Messages   []Message `json:"messages"`
	NextCursor string    `json:"next_cursor,omitempty"`
}

type Store struct{ DB *sql.DB }

const columns = `id,box_id,created_at,content,attachments,results,filed`

func scan(row interface{ Scan(...any) error }, extra ...any) (Message, error) {
	var msg Message
	var attachments, results []byte
	fields := []any{&msg.ID, &msg.BoxID, &msg.CreatedAt, &msg.Content, &attachments, &results, &msg.Filed}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return msg, err
	}
	if err := json.Unmarshal(attachments, &msg.Attachments); err != nil {
		return msg, err
	}
	return msg, json.Unmarshal(results, &msg.Results)
}

func (s Store) Show(ctx context.Context, box, id string) (Message, error) {
	if !ValidID(id) {
		return Message{}, ErrInvalid
	}
	return scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM loom_inbox_messages WHERE box_id=$1 AND id=$2`, box, id))
}

type cursor struct {
	At time.Time
	ID string
}

func (s Store) List(ctx context.Context, box, query string, unfiled bool, before string, limit int) (Page, error) {
	page := Page{Messages: []Message{}}
	if limit < 1 || limit > 50 || len(query) > 300 || strings.ContainsRune(query, 0) || len(before) > 256 {
		return page, ErrInvalid
	}
	var boundary cursor
	if before != "" {
		raw, err := base64.RawURLEncoding.DecodeString(before)
		if err != nil || json.Unmarshal(raw, &boundary) != nil || boundary.At.IsZero() || !ValidID(boundary.ID) {
			return page, ErrInvalid
		}
	}
	var at, id any
	if before != "" {
		at, id = boundary.At, boundary.ID
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM loom_inbox_messages
		WHERE box_id=$1 AND (NOT $2 OR NOT filed)
		AND ($3='' OR strpos(lower(content),lower($3))>0 OR EXISTS
		  (SELECT 1 FROM jsonb_array_elements(attachments) a WHERE strpos(lower(a->>'name'),lower($3))>0))
		AND ($4::timestamptz IS NULL OR (created_at,id)<($4,$5::uuid))
		ORDER BY created_at DESC,id DESC LIMIT $6`, box, unfiled, query, at, id, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	remainingBytes := 1536 * 1024
	for rows.Next() {
		msg, err := scan(rows)
		if err != nil {
			return page, err
		}
		raw, _ := json.Marshal(msg)
		if len(page.Messages) == limit || len(page.Messages) > 0 && len(raw) > remainingBytes {
			last := page.Messages[len(page.Messages)-1]
			raw, _ := json.Marshal(cursor{last.CreatedAt, last.ID})
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
			break
		}
		remainingBytes -= len(raw)
		page.Messages = append(page.Messages, msg)
	}
	return page, rows.Err()
}

func captureReplay(row *sql.Row, principal, fingerprint string) (Message, error) {
	var actor, saved string
	msg, err := scan(row, &actor, &saved)
	if err == nil && (actor != principal || saved != fingerprint) {
		return Message{}, ErrConflict
	}
	return msg, err
}

func (s Store) Replay(ctx context.Context, principal string, in Capture) (Message, error) {
	fingerprint, err := idempotency.RequestHash(in)
	if err != nil {
		return Message{}, err
	}
	return captureReplay(s.DB.QueryRowContext(ctx, `SELECT `+columns+`,principal,fingerprint FROM loom_inbox_messages WHERE id=$1`, in.ID), principal, fingerprint)
}

// Accept commits the original message and its optional task in one transaction.
// The accepted upload receipts have already been checked by the transport.
func (s Store) Accept(ctx context.Context, principal string, in Capture, attachments []Attachment, task func(*sql.Tx) (string, error)) (Message, error) {
	fingerprint, err := idempotency.RequestHash(in)
	if err != nil {
		return Message{}, err
	}
	raw, err := json.Marshal(attachments)
	if err != nil {
		return Message{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback()
	msg, err := scan(tx.QueryRowContext(ctx, `INSERT INTO loom_inbox_messages (id,principal,box_id,fingerprint,content,attachments,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,coalesce($7::timestamptz,clock_timestamp())) ON CONFLICT (id) DO NOTHING RETURNING `+columns,
		in.ID, principal, in.BoxID, fingerprint, in.Content, string(raw), in.SentAt))
	if errors.Is(err, sql.ErrNoRows) {
		return captureReplay(tx.QueryRowContext(ctx, `SELECT `+columns+`,principal,fingerprint FROM loom_inbox_messages WHERE id=$1`, in.ID), principal, fingerprint)
	}
	if err != nil {
		return Message{}, err
	}
	if task != nil {
		id, err := task(tx)
		if err != nil {
			return Message{}, err
		}
		msg.Results = []Link{{ID: in.ID, TaskID: id, Label: in.TaskTitle}}
		links, _ := json.Marshal(msg.Results)
		if _, err := tx.ExecContext(ctx, `UPDATE loom_inbox_messages SET results=$2 WHERE id=$1`, in.ID, string(links)); err != nil {
			return Message{}, err
		}
	}
	return msg, tx.Commit()
}

func (s Store) File(ctx context.Context, box, id string, in Filing, verify func(Link) (Link, error)) (Message, error) {
	if !ValidID(id) || !ValidID(in.RequestID) || in.RequestID == id || in.Link.ID != "" ||
		in.Replace != "" && !ValidID(in.Replace) || len(in.Link.Label) > 240 || strings.ContainsRune(in.Link.Label, 0) {
		return Message{}, ErrInvalid
	}
	if in.Keep {
		if in.Replace != "" || in.Link != (Link{}) {
			return Message{}, ErrInvalid
		}
	} else if (in.Link.File == nil) == (in.Link.TaskID == "") {
		return Message{}, ErrInvalid
	}
	fingerprint, _ := idempotency.RequestHash(in)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback()
	var raw []byte
	msg, err := scan(tx.QueryRowContext(ctx, `SELECT `+columns+`,filing_receipts FROM loom_inbox_messages
		WHERE box_id=$1 AND id=$2 FOR UPDATE`, box, id), &raw)
	if err != nil {
		return msg, err
	}
	var receipts map[string]string
	if err := json.Unmarshal(raw, &receipts); err != nil {
		return msg, err
	}
	if prior, exists := receipts[in.RequestID]; exists {
		if prior != fingerprint {
			return Message{}, ErrConflict
		}
		return msg, nil
	}
	if len(receipts) >= 128 {
		return Message{}, ErrInvalid
	}
	if !in.Keep {
		if n := in.Link.Attachment; n != nil && (*n < 0 || *n >= len(msg.Attachments)) {
			return Message{}, ErrInvalid
		}
		link, err := verify(in.Link)
		if err != nil {
			return Message{}, err
		}
		link.ID = in.RequestID
		if in.Replace != "" {
			pos := slices.IndexFunc(msg.Results, func(old Link) bool { return old.ID == in.Replace })
			if pos < 0 {
				return Message{}, ErrTarget
			}
			msg.Results[pos] = link
		} else if !slices.ContainsFunc(msg.Results, func(old Link) bool {
			sameFile := old.File == nil && link.File == nil || old.File != nil && link.File != nil && *old.File == *link.File
			sameAttachment := old.Attachment == nil && link.Attachment == nil || old.Attachment != nil && link.Attachment != nil && *old.Attachment == *link.Attachment
			return sameFile && sameAttachment && old.TaskID == link.TaskID
		}) {
			msg.Results = append(msg.Results, link)
		}
	}
	receipts[in.RequestID] = fingerprint
	raw, _ = json.Marshal(receipts)
	results, _ := json.Marshal(msg.Results)
	msg.Filed = true
	if _, err := tx.ExecContext(ctx, `UPDATE loom_inbox_messages SET filed=true,results=$2,filing_receipts=$3 WHERE id=$1`, id, string(results), string(raw)); err != nil {
		return Message{}, err
	}
	return msg, tx.Commit()
}

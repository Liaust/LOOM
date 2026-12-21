// Package boards owns the shared boards and tasks stored in Core PostgreSQL.
package boards

import (
	"database/sql"
	"encoding/json"
	"time"
)

type Service struct {
	DB *sql.DB
}

type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	Assignee   string `json:"assignee,omitempty"`
}

type Field struct {
	Type    string   `json:"type"`
	Options []string `json:"options,omitempty"`
}

type BoardSummary struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Purpose   string   `json:"purpose,omitempty"`
	Tags      []string `json:"tags"`
	Inbox     bool     `json:"inbox"`
	Filed     bool     `json:"filed"`
	OpenCount int      `json:"open_count"`
	DoneCount int      `json:"done_count"`
	Version   int64    `json:"version"`
}

type Board struct {
	BoardSummary
	Fields              map[string]Field `json:"fields"`
	Links               []Link           `json:"links"`
	Backlinks           []Link           `json:"backlinks"`
	LinksNextCursor     string           `json:"links_next_cursor,omitempty"`
	BacklinksNextCursor string           `json:"backlinks_next_cursor,omitempty"`
}

type TaskSummary struct {
	ID         string   `json:"id"`
	BoardID    string   `json:"board_id"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	Assignee   string   `json:"assignee,omitempty"`
	DueDate    string   `json:"due_date,omitempty"`
	Tags       []string `json:"tags"`
	Version    int64    `json:"version"`
	Referenced bool     `json:"referenced,omitempty"`
}

type Task struct {
	TaskSummary
	Body                string                     `json:"body,omitempty"`
	Values              map[string]json.RawMessage `json:"values"`
	CompletedAt         *time.Time                 `json:"completed_at,omitempty"`
	Question            *Note                      `json:"question,omitempty"`
	Notes               []Note                     `json:"notes"`
	Links               []Link                     `json:"links"`
	Backlinks           []Link                     `json:"backlinks"`
	NotesNextCursor     string                     `json:"notes_next_cursor,omitempty"`
	LinksNextCursor     string                     `json:"links_next_cursor,omitempty"`
	BacklinksNextCursor string                     `json:"backlinks_next_cursor,omitempty"`
}

type Note struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	Author     string    `json:"author"`
	Needs      string    `json:"needs,omitempty"`
	QuestionID string    `json:"question_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type FileRef struct {
	ID   string `json:"id,omitempty"`
	Root string `json:"root,omitempty"`
	Path string `json:"path,omitempty"`
	Host string `json:"host,omitempty"`
}

type Link struct {
	ID          string   `json:"id"`
	Label       string   `json:"label,omitempty"`
	SourceBoard string   `json:"source_board_id,omitempty"`
	SourceTask  string   `json:"source_task_id,omitempty"`
	BoardID     string   `json:"board_id,omitempty"`
	TaskID      string   `json:"task_id,omitempty"`
	TaskBoardID string   `json:"task_board_id,omitempty"`
	TaskStatus  string   `json:"task_status,omitempty"`
	File        *FileRef `json:"file,omitempty"`
	URL         string   `json:"url,omitempty"`
}

type Mutation struct {
	ID         string `json:"id"`
	Version    int64  `json:"version,omitempty"`
	BoardID    string `json:"board_id,omitempty"`
	Status     string `json:"status,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
}

type MutationRequest struct {
	RequestID string `json:"request_id,omitempty"`
	IfVersion int64  `json:"if_version,omitempty"`
}

// Actor is resolved by the authenticated transport. An assignee never confers access.
type Actor struct {
	Principal string
	Label     string
}

type BoardInput struct {
	MutationRequest
	Title   *string           `json:"title,omitempty"`
	Purpose json.RawMessage   `json:"purpose,omitempty"`
	Tags    *[]string         `json:"tags,omitempty"`
	Fields  map[string]*Field `json:"fields,omitempty"`
	Filed   *bool             `json:"filed,omitempty"`
}

type TaskInput struct {
	MutationRequest
	Title    *string                    `json:"title,omitempty"`
	BoardID  string                     `json:"board_id,omitempty"`
	Body     json.RawMessage            `json:"body,omitempty"`
	Assignee json.RawMessage            `json:"assignee,omitempty"`
	DueDate  json.RawMessage            `json:"due_date,omitempty"`
	Tags     *[]string                  `json:"tags,omitempty"`
	Values   map[string]json.RawMessage `json:"values,omitempty"`
	Status   string                     `json:"status,omitempty"`
}

type NoteInput struct {
	MutationRequest
	Kind       string `json:"kind"`
	Text       string `json:"text,omitempty"`
	Needs      string `json:"needs,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
}

type LinkInput struct {
	MutationRequest
	BoardID string   `json:"board_id,omitempty"`
	TaskID  string   `json:"task_id,omitempty"`
	File    *FileRef `json:"file,omitempty"`
	URL     string   `json:"url,omitempty"`
	Label   string   `json:"label,omitempty"`
}

type BoardFilter struct {
	Text, Tag, Filed, Cursor string
	Limit                    int
}

type TaskFilter struct {
	BoardID, Text, Tag, Status, Assignee, Needs, DueBefore, Where, Cursor string
	IncludeRefs                                                           bool
	Limit                                                                 int
}

type Error struct {
	Code           string   `json:"code"`
	Message        string   `json:"message"`
	Hint           string   `json:"hint,omitempty"`
	ID             string   `json:"id,omitempty"`
	CurrentVersion int64    `json:"current_version,omitempty"`
	QuestionID     string   `json:"question_id,omitempty"`
	Field          string   `json:"field,omitempty"`
	Choices        []string `json:"choices,omitempty"`
	Keys           []string `json:"keys,omitempty"`
	Count          int      `json:"count,omitempty"`
	Examples       []string `json:"examples,omitempty"`
}

func (e *Error) Error() string { return e.Message }

package history

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"loom.local/loom/internal/observation"
)

type pagePosition struct {
	through int64
	start   int64
	seq     int64
}

type historyQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ReadRecords returns visible point and overlapping window evidence in
// chronological order. Cursor continuation excludes arrivals after page one,
// including records whose event time would sort inside earlier pages.
func (s *Store) ReadRecords(ctx context.Context, scope observation.Scope, query observation.Query, cursor string) (observation.RecordPage, error) {
	if err := ctx.Err(); err != nil {
		return observation.RecordPage{}, err
	}
	q, err := query.Normalize(scope)
	if err != nil {
		return observation.RecordPage{}, err
	}
	position, err := s.decodeCursor(scope, q, cursor)
	if err != nil {
		return observation.RecordPage{}, err
	}
	ctxRead, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	page, err := s.readPage(ctxRead, scope, q, position)
	if err != nil {
		return observation.RecordPage{}, historyError(ctx, err)
	}
	return page, nil
}

func predicates(scope observation.Scope, q observation.Query) (string, []any) {
	parts := []string{"box = ?"}
	args := []any{scope.BoxID()}
	for _, filter := range []struct{ field, value string }{
		{"node", scope.HostNodeID()}, {"node", q.NodeID}, {"job", q.JobID}, {"service", q.ServiceID},
	} {
		if filter.value != "" {
			parts = append(parts, filter.field+" = ?")
			args = append(args, filter.value)
		}
	}
	return strings.Join(parts, " AND "), args
}

func (s *Store) readPage(ctx context.Context, scope observation.Scope, q observation.Query, position pagePosition) (observation.RecordPage, error) {
	if !s.file.present() {
		return observation.RecordPage{}, errors.New("history file is unavailable")
	}
	first := position.seq == 0
	if first {
		if err := s.reader.QueryRowContext(ctx, `SELECT coalesce(max(seq), 0) FROM records`).Scan(&position.through); err != nil {
			return observation.RecordPage{}, err
		}
	}
	where, args := predicates(scope, q)
	query := `SELECT start_ns, seq, payload FROM records WHERE ` + where + `
		AND start_ns < ? AND (end_ns > ? OR (end_ns IS NULL AND start_ns >= ?)) AND seq <= ?`
	args = append(args, q.Until.UnixNano(), q.From.UnixNano(), q.From.UnixNano(), position.through)
	if !first {
		query += ` AND (start_ns, seq) > (?, ?)`
		args = append(args, position.start, position.seq)
	}
	query += ` ORDER BY start_ns, seq LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(args, q.Limit+1)...)
	if err != nil {
		return observation.RecordPage{}, err
	}
	page, err := s.scanRecords(rows, scope, q, position.through)
	if err != nil {
		return observation.RecordPage{}, err
	}
	err = s.readWarnings(ctx, s.reader, scope, q, first, &page)
	return page, err
}

func (s *Store) readWarnings(ctx context.Context, db historyQueryer, scope observation.Scope, q observation.Query, first bool, page *observation.RecordPage) error {
	limit := 0
	if first {
		gaps, omitted, err := readLosses(ctx, db, scope, q)
		if err != nil {
			return err
		}
		remaining := observation.MaxLimit - len(page.Gaps)
		if len(gaps) > remaining {
			gaps, omitted = gaps[:remaining], true
		}
		page.Gaps = append(page.Gaps, gaps...)
		page.Truncated = page.Truncated || omitted
		limit = observation.MaxLimit - len(page.Gaps)
	}
	coverage, missing, err := readCoverage(ctx, db, scope, q, coverageDetail, limit)
	page.Truncated = page.Truncated || missing || len(coverage) > 0
	page.Gaps = append(page.Gaps, coverage...)
	if first && err == nil {
		pending, omitted := s.loss.readPending(scope, q, observation.MaxLimit-len(page.Gaps))
		page.Gaps = append(page.Gaps, pending...)
		page.Truncated = page.Truncated || omitted
	}
	return err
}

func (s *Store) scanRecords(rows *sql.Rows, scope observation.Scope, q observation.Query, through int64) (observation.RecordPage, error) {
	defer rows.Close()
	var page observation.RecordPage
	position := pagePosition{through: through}
	for rows.Next() {
		if len(page.Records) == q.Limit {
			cursor, err := s.encodeCursor(scope, q, position)
			page.NextCursor = cursor
			return page, err
		}
		var payload []byte
		if err := rows.Scan(&position.start, &position.seq, &payload); err != nil {
			return observation.RecordPage{}, err
		}
		var record observation.Observation
		if err := json.Unmarshal(payload, &record); err != nil || record.Validate() != nil || !recordMatches(record, scope, q) {
			return observation.RecordPage{}, errors.New("invalid stored evidence")
		}
		page.Records = append(page.Records, record)
	}
	return page, rows.Err()
}

func recordMatches(record observation.Observation, scope observation.Scope, q observation.Query) bool {
	loc := locate(record)
	matchesDimensions := scope.Allows(loc.scope) && (q.NodeID == "" || loc.scope.NodeID == q.NodeID) &&
		(q.JobID == "" || loc.job == q.JobID) && (q.ServiceID == "" || loc.service == q.ServiceID)
	if record.Window != nil {
		return matchesDimensions && q.Overlaps(*record.Window)
	}
	return matchesDimensions && q.Contains(*record.At)
}

func cursorBinding(scope observation.Scope, q observation.Query) []byte {
	// Query times are validated, UTC and bounded. These scalars always marshal.
	binding, _ := json.Marshal([8]any{scope.HostNodeID(), scope.BoxID(), q.NodeID, q.JobID,
		q.ServiceID, q.From.UnixNano(), q.Until.UnixNano(), q.Limit})
	return binding
}

const positionBytes = 3 * 8

func (s *Store) encodeCursor(scope observation.Scope, q observation.Query, p pagePosition) (string, error) {
	var data [positionBytes]byte
	binary.BigEndian.PutUint64(data[:8], uint64(p.through))
	binary.BigEndian.PutUint64(data[8:16], uint64(p.start))
	binary.BigEndian.PutUint64(data[16:], uint64(p.seq))
	nonce := make([]byte, s.cursor.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.cursor.Seal(nonce, nonce, data[:], cursorBinding(scope, q))), nil
}

func (s *Store) decodeCursor(scope observation.Scope, q observation.Query, cursor string) (pagePosition, error) {
	if cursor == "" {
		return pagePosition{}, nil
	}
	nonceSize := s.cursor.NonceSize()
	if len(cursor) != base64.RawURLEncoding.EncodedLen(nonceSize+positionBytes+s.cursor.Overhead()) {
		return pagePosition{}, observation.ErrInvalidQuery
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return pagePosition{}, observation.ErrInvalidQuery
	}
	verified, err := s.cursor.Open(nil, data[:nonceSize], data[nonceSize:], cursorBinding(scope, q))
	if err != nil {
		return pagePosition{}, observation.ErrInvalidQuery
	}
	return pagePosition{
		through: int64(binary.BigEndian.Uint64(verified[:8])),
		start:   int64(binary.BigEndian.Uint64(verified[8:16])),
		seq:     int64(binary.BigEndian.Uint64(verified[16:])),
	}, nil
}

func utcNano(ns int64) time.Time { return time.Unix(0, ns).UTC() }

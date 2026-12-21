package history

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/observation"
	_ "modernc.org/sqlite"
)

const (
	databaseName  = "history.sqlite"
	applicationID = 0x4c4f4f48 // LOOH
	schemaVersion = 3
)

const schema = `
CREATE TABLE history_meta (id INTEGER PRIMARY KEY CHECK (id = 1), cursor_key BLOB NOT NULL);
CREATE TABLE records (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    node TEXT NOT NULL, box TEXT NOT NULL, source TEXT NOT NULL, evidence TEXT NOT NULL,
    kind TEXT NOT NULL, job TEXT NOT NULL, service TEXT NOT NULL,
    start_ns INTEGER NOT NULL, end_ns INTEGER, payload BLOB NOT NULL,
    UNIQUE (node, box, source, evidence)
);
CREATE INDEX records_box_time ON records (box, start_ns, seq);
CREATE INDEX records_node_time ON records (node, box, start_ns, seq);
CREATE INDEX records_service_time ON records (box, service, start_ns, seq);
CREATE INDEX records_host_service_time ON records (node, box, service, start_ns, seq);
CREATE INDEX records_job_time ON records (box, job, start_ns, seq);
CREATE TABLE losses (
    node TEXT NOT NULL, box TEXT NOT NULL, source TEXT NOT NULL,
    job TEXT NOT NULL, service TEXT NOT NULL, minute_ns INTEGER NOT NULL,
    start_ns INTEGER NOT NULL, last_ns INTEGER NOT NULL, count INTEGER NOT NULL,
    PRIMARY KEY (node, box, source, job, service, minute_ns)
) WITHOUT ROWID;
CREATE INDEX losses_box_time ON losses (box, minute_ns);
CREATE INDEX losses_node_time ON losses (node, box, minute_ns);
`

type storeFile struct {
	*os.File
	path        string
	info        os.FileInfo
	initialized bool
	statusFiles recorderFiles
}

func lockDatabase(directory string) (*storeFile, error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("history directory must be absolute")
	}
	dir, err := os.Lstat(directory)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("history directory is unavailable or not private")
	}
	path := filepath.Join(directory, databaseName)
	// Lock a dedicated sidecar. On Darwin flock on the database itself
	// conflicts with SQLite's POSIX locks.
	lock, _, err := openPrivateFile(path+".lock", true)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}
	initialized, err := knownStore(lock)
	if err != nil {
		lock.Close()
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0) {
			lock.Close()
			return nil, errors.New("history sidecar is unavailable or not private")
		}
	}
	file, info, err := openPrivateFile(path, !initialized)
	if err != nil {
		lock.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		lock.Close()
		return nil, err
	}
	resolved, _ := filepath.EvalSymlinks(directory)
	return &storeFile{File: lock, path: path, info: info, initialized: initialized,
		statusFiles: recorderFiles{directory: dir, resolvedDirectory: resolved}}, nil
}

func knownStore(lock *os.File) (bool, error) {
	info, err := lock.Stat()
	if err != nil || info.Size() == 0 {
		return false, err
	}
	var marker [1]byte
	if _, err := lock.ReadAt(marker[:], 0); err != nil {
		return false, err
	}
	if info.Size() != 1 || marker[0] != 1 {
		return false, errors.New("unrecognized history lock marker")
	}
	return true, nil
}

func openPrivateFile(path string, create bool) (*os.File, os.FileInfo, error) {
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return nil, nil, errors.New("history database is unavailable or not private")
	}
	return file, info, nil
}

func (f *storeFile) present() bool {
	info, err := os.Lstat(f.path)
	return err == nil && os.SameFile(info, f.info) && info.Mode().Perm()&0o077 == 0
}

func openDatabase(ctx context.Context, directory string, limits storeLimits) (_ *storeFile, _ *sql.DB, _ *sql.DB, _ []byte, err error) {
	file, err := lockDatabase(directory)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer func() {
		if err != nil {
			file.Close()
		}
	}()
	writer, err := openPool(file.path, 1, false, limits.databaseBytes)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer func() {
		if err != nil {
			writer.Close()
		}
	}()
	var pageSize, pages int64
	if err := writer.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil || pageSize != sqlitePageSize {
		return nil, nil, nil, nil, errors.New("unsupported history page size")
	}
	if err := writer.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil || pages > limits.databaseBytes/sqlitePageSize {
		return nil, nil, nil, nil, errors.New("history database exceeds its page budget")
	}
	key, err := migrate(ctx, writer, !file.initialized, limits.hostTrends)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var mode string
	if err := writer.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil || mode != "wal" {
		return nil, nil, nil, nil, errors.New("history WAL mode unavailable")
	}
	reader, err := openPool(file.path, 2, true, 0)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if err := reader.PingContext(ctx); err != nil {
		reader.Close()
		return nil, nil, nil, nil, err
	}
	// Keep a durable initialized marker in the writer-lock sidecar. A later
	// open can distinguish an absent history database from a first launch.
	if !file.initialized {
		if _, err := file.WriteAt([]byte{1}, 0); err != nil {
			reader.Close()
			return nil, nil, nil, nil, err
		}
		if err := file.Sync(); err != nil {
			reader.Close()
			return nil, nil, nil, nil, err
		}
	}
	if wal, err := os.Lstat(file.path + "-wal"); err == nil && privateRegular(wal) {
		file.statusFiles.wal = wal
	}
	return file, writer, reader, key, nil
}

func openPool(path string, connections int, readOnly bool, databaseBytes int64) (*sql.DB, error) {
	options := url.Values{"mode": {"rw"}, "_pragma": {"busy_timeout(50)", "trusted_schema(OFF)"}}
	if readOnly {
		options.Set("mode", "ro")
		options.Add("_pragma", "query_only(ON)")
	} else {
		options.Add("_pragma", "synchronous(NORMAL)")
		options.Add("_pragma", "wal_autocheckpoint(256)")
		options.Add("_pragma", "cache_spill(OFF)")
		options.Add("_pragma", fmt.Sprintf("max_page_count(%d)", databaseBytes/sqlitePageSize))
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(connections)
	db.SetMaxIdleConns(connections)
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB, allowNew, hostTrends bool) ([]byte, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var app, version int
	if err := tx.QueryRowContext(ctx, `PRAGMA application_id`).Scan(&app); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, err
	}
	if allowNew && app == 0 && version == 0 {
		var populated bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema)`).Scan(&populated); err != nil {
			return nil, err
		}
		if populated {
			return nil, errors.New("unrecognized history schema")
		}
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return nil, err
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO history_meta (id, cursor_key) VALUES (1, ?)`, key); err != nil {
			return nil, err
		}
		pragmas := fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=1", applicationID)
		if _, err := tx.ExecContext(ctx, pragmas); err != nil {
			return nil, err
		}
		version = 1
	} else if app != applicationID || version < 1 || version > schemaVersion {
		return nil, errors.New("unrecognized history version")
	}
	if version == 1 {
		if err := migrateRetention(ctx, tx); err != nil {
			return nil, err
		}
	}
	if version < 3 {
		if err := migrateHourly(ctx, tx); err != nil {
			return nil, err
		}
	}
	var key []byte
	var detailBefore, closedBefore, hourlyFrom int64
	if err := tx.QueryRowContext(ctx, `SELECT cursor_key, detail_before, closed_before, hourly_from FROM history_meta WHERE id=1`).
		Scan(&key, &detailBefore, &closedBefore, &hourlyFrom); err != nil {
		return nil, err
	}
	if len(key) != 32 || closedBefore > detailBefore {
		return nil, errors.New("invalid history metadata")
	}
	for _, check := range [...]string{
		`SELECT seq, node, box, source, evidence, kind, job, service, start_ns, end_ns, retire_ns, payload FROM records LIMIT 0`,
		`SELECT node, box, source, job, service, minute_ns, start_ns, last_ns, count FROM losses LIMIT 0`,
		`SELECT entry, node, box, source, job, service, mode, start_ns, last_ns FROM coverage LIMIT 0`,
		`SELECT entry, node, box, source, job, service, kind, series, resolution, start_ns, end_ns, data FROM rollups LIMIT 0`,
		`SELECT node, service, start_ns, end_ns, data FROM hourly_rollups INDEXED BY hourly_rollups_retire LIMIT 0`,
	} {
		rows, err := tx.QueryContext(ctx, check)
		if err != nil {
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	if err := ensureActivityOverlapIndex(ctx, tx); err != nil {
		return nil, err
	}
	if hostTrends {
		if _, err := tx.ExecContext(ctx, hostTrendsSchema); err != nil {
			return nil, err
		}
	}
	return key, tx.Commit()
}

const insertRecord = `INSERT INTO records
    (node, box, source, evidence, kind, job, service, start_ns, end_ns, payload, retire_ns)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT (node, box, source, evidence) DO NOTHING`

func (s *Store) write(ctx context.Context, batch []pendingRecord, losses map[lossKey]lossCount, now time.Time) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	detailRoom, err := s.writeSpace(ctx, tx)
	if err != nil {
		return err
	}
	var rotatedBefore int64
	if err := tx.QueryRowContext(ctx, `SELECT detail_before FROM history_meta WHERE id=1`).Scan(&rotatedBefore); err != nil {
		return err
	}
	detailBefore := max(rotatedBefore, shiftTime(now.UnixNano(), -observation.MaxSpan))
	oldest := shiftTime(shiftTime(detailBefore, observation.MaxSpan), -longRetention)
	var expired, inserted uint64
	var hostTrendChanged bool
	var skippedDetail []pendingRecord
	for _, entry := range batch {
		if entry.optionalDetail && !detailRoom {
			skippedDetail = append(skippedDetail, entry)
			continue
		}
		loc := entry.location
		edge := eventEdge(loc)
		if entry.trend {
			if edge > oldest {
				changed, err := putHostTrend(ctx, tx, entry)
				if err != nil {
					return err
				}
				if changed {
					inserted++
					hostTrendChanged = true
				}
			}
			continue
		}
		if edge <= oldest || (detailed(entry.kind) && edge <= detailBefore) {
			expired++
			if edge > oldest {
				if err := addCoverage(ctx, tx, loc, entry.key.Source, coverageSkipped); err != nil {
					return err
				}
			}
			continue
		}
		result, err := tx.ExecContext(ctx, insertRecord, loc.scope.NodeID, loc.scope.BoxID, entry.key.Source,
			entry.key.ID, entry.kind, loc.job, loc.service, loc.start, loc.end, entry.payload,
			shiftTime(edge, keepFor(entry.kind)))
		if err != nil {
			return err
		}
		// The SQLite driver returns the row count from the completed statement
		// without another query. A deduplicated record has no affected row.
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 0 && entry.kind == observation.KindGap && rollupSource(entry.key.Source) {
			if err := addCoverage(ctx, tx, loc, entry.key.Source, coverageInput); err != nil {
				return err
			}
		}
		inserted += uint64(rows)
	}
	if err := persistLosses(ctx, tx, losses, oldest); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.dropped.Add(expired)
	for _, entry := range skippedDetail {
		s.lose(entry)
	}
	s.persisted.Add(inserted)
	if hostTrendChanged {
		select {
		case s.hostTrendsChanged <- struct{}{}:
		default:
		}
	}
	return nil
}

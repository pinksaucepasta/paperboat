package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store/storesqlc"
)

// OpenReadOnly reads an existing store without creating, migrating, changing
// permissions, or checkpointing it. The caller owns exclusion from session writers.
func OpenReadOnly(ctx context.Context, root string) (_ *Store, resultErr error) {
	defer protectStoreError(&resultErr)
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, ErrCorrupt
	}
	path := filepath.Join(root, "state.db")
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrCorrupt
	}
	dsn := &url.URL{Scheme: "file", Path: sqliteURIPath(path)}
	query := dsn.Query()
	query.Set("mode", "ro")
	query.Add("_pragma", "query_only(ON)")
	query.Add("_pragma", "busy_timeout(5000)")
	dsn.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, db.Close())
		}
	}()
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version != CurrentVersion {
		return nil, ErrIncompatible
	}
	if err := validateDatabaseSchema(ctx, db); err != nil {
		return nil, err
	}
	s := &Store{db: db, q: storesqlc.New(db), readOnly: true}
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// DeleteStoppedSession deletes a session and its output from the store of a process that has ended, whatever version wrote
// it, and reports whether the store had it. The caller holds the store's lock. It never migrates the store: an update
// that is rolled back starts that version again.
func DeleteStoppedSession(ctx context.Context, root, id string) (found bool, resultErr error) {
	defer protectStoreError(&resultErr)
	path := filepath.Join(root, "state.db")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !filepath.IsAbs(root) || !info.Mode().IsRegular() {
		return false, ErrCorrupt
	}
	dsn := &url.URL{Scheme: "file", Path: sqliteURIPath(path)}
	query := dsn.Query()
	query.Set("mode", "rw")
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "foreign_keys(ON)") // the output goes with its session
	dsn.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	result, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed > 0, err
}

// BoundedSessionMetadata reads the records that fit both bounds, in one read transaction. The oldest sessions that are
// over (closed or exited) are left out first; only the others can be too many. all is false when
// the bytes left some out; the count leaves out the same ones in every list of terminals.
func (s *Store) BoundedSessionMetadata(ctx context.Context, maximum, maximumBytes int) (_ []Session, all bool, resultErr error) {
	defer protectStoreError(&resultErr)
	if maximum < 1 || maximumBytes < 1 {
		return nil, false, ErrResultTooLarge
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	const bounded = ` FROM (SELECT *,ROW_NUMBER() OVER newest AS position,SUM(length(CAST(id AS BLOB))+length(CAST(name AS BLOB))+length(CAST(cwd AS BLOB))+COALESCE(length(CAST(exit_signal AS BLOB)),0)) OVER newest AS bytes
 FROM sessions WINDOW newest AS (ORDER BY state IN ('closed','exited'),COALESCE(exited_at,updated_at) DESC,id ROWS UNBOUNDED PRECEDING))`
	var tooLarge bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+bounded+` WHERE state NOT IN ('closed','exited') AND (position>? OR bytes>?))`, maximum, maximumBytes).Scan(&tooLarge); err != nil {
		return nil, false, err
	}
	if tooLarge {
		return nil, false, ErrResultTooLarge
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,cwd,columns,rows,state,generation,exit_code,COALESCE(exit_signal,''),exited_at,earliest_sequence,latest_sequence`+bounded+` WHERE position<=? AND bytes<=? ORDER BY name,id`, maximum, maximumBytes)
	if err != nil {
		return nil, false, err
	}
	defer func() { resultErr = errors.Join(resultErr, rows.Close()) }()
	records := []Session{}
	for rows.Next() {
		var record Session
		var columns, lines, generation, earliest, latest int64
		var exitCode, exitedAt sql.NullInt64
		if err := rows.Scan(&record.ID, &record.Name, &record.CWD, &columns, &lines, &record.State, &generation, &exitCode, &record.ExitSignal, &exitedAt, &earliest, &latest); err != nil {
			return nil, false, err
		}
		if columns < 1 || columns > 65535 || lines < 1 || lines > 65535 || generation < 1 || earliest < 0 || latest < earliest {
			return nil, false, ErrCorrupt
		}
		record.Columns, record.Rows = uint16(columns), uint16(lines)
		record.Generation, record.EarliestSequence, record.LatestSequence = uint64(generation), uint64(earliest), uint64(latest)
		if exitCode.Valid {
			value := int(exitCode.Int64)
			record.ExitCode = &value
		}
		if exitedAt.Valid {
			value := time.Unix(0, exitedAt.Int64).UTC()
			record.ExitedAt = &value
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1`+bounded+` WHERE position<=? AND bytes>?)`, maximum, maximumBytes).Scan(&all); err != nil {
		return nil, false, err
	}
	return records, all, tx.Commit()
}

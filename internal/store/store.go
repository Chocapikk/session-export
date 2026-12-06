// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package store gives read access to a Session Desktop database through a
// private, decrypted, temporary copy.
package store

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go SQLite driver

	"github.com/Chocapikk/session-export/internal/profile"
	"github.com/Chocapikk/session-export/internal/sqlcipher"
)

// Schema versions of Session Desktop, as recorded in table loki_schema.
//
// The tables and columns read here were checked against every migration of
// Session Desktop up to MaxCheckedSchemaVersion. They all exist from version
// 24 on, which moved the conversation fields out of a JSON blob and into
// columns. A database older than that is refused. A database newer than the
// last checked version is read, after the same check of tables and columns,
// and reported through Store.SchemaNewer.
const (
	MinSchemaVersion        = 24
	MaxCheckedSchemaVersion = 58
)

// ErrWrongKey means the database could not be decrypted with the given key.
var ErrWrongKey = sqlcipher.ErrWrongKey

// SchemaError reports a database layout the tool does not know.
type SchemaError struct {
	Version int    // 0 if it could not be read
	Detail  string // what was missing, if anything
}

func (e *SchemaError) Error() string {
	if e.Detail != "" {
		return "unknown database schema: " + e.Detail
	}
	return fmt.Sprintf("database schema version %d is too old (minimum: %d); open the profile once with a current Session Desktop",
		e.Version, MinSchemaVersion)
}

// Store is an open, read-only snapshot of a profile database.
type Store struct {
	db            *sql.DB
	tmpDir        string
	SchemaVersion int
	// SchemaNewer is true when the schema version is above the last one the
	// queries were checked against.
	SchemaNewer bool
	OurID       string
}

// requiredColumns lists everything the queries below rely on.
var requiredColumns = map[string][]string{
	"conversations": {"id", "type", "nickname", "displayNameInProfile", "active_at"},
	"messages": {"id", "conversationId", "type", "source", "body", "sent_at",
		"received_at", "isDeleted", "json"},
	"items": {"id", "json"},
}

// Open copies the database of the profile and its write-ahead log to a fresh
// private temporary directory, decrypts the copy there and opens it read-only.
// Nothing is written to the profile. Close removes the temporary directory.
func Open(prof profile.Profile, key sqlcipher.Key) (st *Store, err error) {
	tmp, err := os.MkdirTemp("", "session-export-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary directory: %w", err)
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	if err := os.Chmod(tmp, 0o700); err != nil {
		return nil, err
	}

	encDB := filepath.Join(tmp, "copy.sqlite")
	encWAL := encDB + "-wal"
	if err := snapshot(prof, encDB, encWAL); err != nil {
		return nil, err
	}
	plain := filepath.Join(tmp, "plain.sqlite")
	if _, err := sqlcipher.Decrypt(encDB, encWAL, plain, key); err != nil {
		return nil, err
	}
	os.Remove(encDB)
	os.Remove(encWAL)

	db, err := sql.Open("sqlite", fileURI(plain))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	st = &Store{db: db, tmpDir: tmp}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	if err := st.checkSchema(); err != nil {
		return nil, err
	}
	st.OurID, err = st.ourID()
	if err != nil {
		return nil, err
	}
	return st, nil
}

// Close closes the database and removes the temporary copy.
func (s *Store) Close() error {
	err := s.db.Close()
	if rerr := os.RemoveAll(s.tmpDir); err == nil {
		err = rerr
	}
	return err
}

func fileURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows drive letter
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&immutable=1"}
	return u.String()
}

// snapshot copies the database and its log. Session may write while the copy
// is running, so the two source files are compared before and after, and the
// copy is retried until it saw both of them unchanged.
func snapshot(prof profile.Profile, dstDB, dstWAL string) error {
	const attempts = 6
	for i := 0; i < attempts; i++ {
		before, err := fingerprint(prof)
		if err != nil {
			return err
		}
		// The log is copied first because it is the file that changes most
		// often; the comparison below is what guarantees a consistent pair.
		if err := copyFile(prof.WALPath(), dstWAL, true); err != nil {
			return err
		}
		if err := copyFile(prof.DBPath(), dstDB, false); err != nil {
			return err
		}
		after, err := fingerprint(prof)
		if err != nil {
			return err
		}
		if before == after {
			return nil
		}
		time.Sleep(time.Duration(100*(i+1)) * time.Millisecond)
	}
	return errors.New("the database kept changing while it was copied, try again")
}

type fileState struct {
	size  int64
	mtime time.Time
}

func fingerprint(prof profile.Profile) ([2]fileState, error) {
	var fp [2]fileState
	for i, path := range []string{prof.DBPath(), prof.WALPath()} {
		info, err := os.Stat(path)
		if err != nil {
			if i == 1 && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fp, fmt.Errorf("cannot read the Session database in %s", prof.Dir)
		}
		fp[i] = fileState{info.Size(), info.ModTime()}
	}
	return fp, nil
}

func copyFile(src, dst string, optional bool) error {
	in, err := os.Open(src)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			os.Remove(dst)
			return nil
		}
		return fmt.Errorf("cannot read %s", filepath.Base(src))
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	return out.Close()
}

func (s *Store) checkSchema() error {
	for table, cols := range requiredColumns {
		have := map[string]bool{}
		rows, err := s.db.Query("SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			return fmt.Errorf("read schema: %w", err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			have[name] = true
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(have) == 0 {
			return &SchemaError{Detail: "table " + table + " is missing"}
		}
		for _, c := range cols {
			if !have[c] {
				return &SchemaError{Detail: "column " + table + "." + c + " is missing"}
			}
		}
	}
	var version sql.NullInt64
	if err := s.db.QueryRow("SELECT MAX(version) FROM loki_schema").Scan(&version); err != nil {
		return &SchemaError{Detail: "the schema version cannot be read"}
	}
	s.SchemaVersion = int(version.Int64)
	if s.SchemaVersion < MinSchemaVersion {
		return &SchemaError{Version: s.SchemaVersion}
	}
	s.SchemaNewer = s.SchemaVersion > MaxCheckedSchemaVersion
	return nil
}

// item returns the "value" field of a row of the items table, or nil.
func (s *Store) item(id string) (json.RawMessage, error) {
	var raw sql.NullString
	err := s.db.QueryRow("SELECT json FROM items WHERE id = ?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || !raw.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw.String), &wrapper); err != nil {
		return nil, nil
	}
	return wrapper.Value, nil
}

func (s *Store) itemString(id string) (string, error) {
	raw, err := s.item(id)
	if err != nil || raw == nil {
		return "", err
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", nil
	}
	return v, nil
}

// ourID returns the account id of the profile owner, or "" if the profile
// has no account yet. It is stored as "<id>.<device number>".
func (s *Store) ourID() (string, error) {
	v, err := s.itemString("number_id")
	if err != nil {
		return "", err
	}
	id, _, _ := strings.Cut(v, ".")
	return id, nil
}

// AttachmentKey returns the key that encrypts attachments on disk, or nil if
// the profile has none.
func (s *Store) AttachmentKey() ([]byte, error) {
	v, err := s.itemString("local_attachment_encrypted_key")
	if err != nil || v == "" {
		return nil, err
	}
	key, err := hex.DecodeString(v)
	if err != nil || len(key) != 32 {
		return nil, errors.New("the attachment key has an unexpected format")
	}
	return key, nil
}

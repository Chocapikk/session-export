// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package sqlcipher_test

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Chocapikk/session-export/internal/fixture"
	"github.com/Chocapikk/session-export/internal/sqlcipher"
)

func countMessages(t *testing.T, path string) (n int, check string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM messages").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n, check
}

func TestDecryptMatchesPlainDatabase(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts fixture.Options
	}{
		{"with write-ahead log", fixture.Options{}},
		{"checkpointed", fixture.Options{NoWAL: true}},
		{"passphrase", fixture.Options{Password: "correct horse battery staple"}},
		{"hexadecimal password", fixture.Options{Password: "abc123"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture.New(t, tc.opts)
			out := filepath.Join(t.TempDir(), "plain.sqlite")
			st, err := sqlcipher.Decrypt(f.Profile.DBPath(), f.Profile.WALPath(), out, f.Key())
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if tc.opts.NoWAL != (st.WALFrames == 0) {
				t.Errorf("applied %d log frames, NoWAL=%v", st.WALFrames, tc.opts.NoWAL)
			}
			want, _ := countMessages(t, f.PlainPath())
			got, check := countMessages(t, out)
			if check != "ok" {
				t.Errorf("integrity_check: %s", check)
			}
			if got != want || got < 60 {
				t.Errorf("got %d messages, want %d", got, want)
			}
			if info, _ := os.Stat(out); info.Mode().Perm() != 0o600 {
				t.Errorf("mode %v, want 0600", info.Mode().Perm())
			}
		})
	}
}

// Without the log, only the messages of the checkpointed part are visible:
// this proves that the default fixture really keeps data in the log.
func TestLogHoldsRecentMessages(t *testing.T) {
	f := fixture.New(t, fixture.Options{})
	dir := t.TempDir()
	with, without := filepath.Join(dir, "with"), filepath.Join(dir, "without")
	if _, err := sqlcipher.Decrypt(f.Profile.DBPath(), f.Profile.WALPath(), with, f.Key()); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlcipher.Decrypt(f.Profile.DBPath(), "", without, f.Key()); err != nil {
		t.Fatal(err)
	}
	a, _ := countMessages(t, with)
	b, _ := countMessages(t, without)
	if a-b != 40 {
		t.Errorf("log adds %d messages, want 40", a-b)
	}
}

func TestDecryptErrors(t *testing.T) {
	f := fixture.New(t, fixture.Options{})
	dir := t.TempDir()

	wrong, _ := sqlcipher.RawHexKey("00000000000000000000000000000000000000000000000000000000000000ff")
	out := filepath.Join(dir, "wrong")
	if _, err := sqlcipher.Decrypt(f.Profile.DBPath(), f.Profile.WALPath(), out, wrong); !errors.Is(err, sqlcipher.ErrWrongKey) {
		t.Errorf("wrong key: got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a file was left behind after a wrong key")
	}

	if _, err := sqlcipher.Decrypt(f.PlainPath(), "", filepath.Join(dir, "plain"), f.Key()); !errors.Is(err, sqlcipher.ErrNotEncrypted) {
		t.Errorf("plain database: got %v", err)
	}

	// A flipped bit in a later page must be detected, not decrypted.
	data, err := os.ReadFile(f.Profile.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-sqlcipher.PageSize+100] ^= 1
	bad := filepath.Join(dir, "bad.sqlite")
	if err := os.WriteFile(bad, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(dir, "bad.plain")
	if _, err := sqlcipher.Decrypt(bad, "", out, f.Key()); err == nil {
		t.Error("a damaged page was accepted")
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a file was left behind after a damaged page")
	}
}

func TestEncryptIsNotPlain(t *testing.T) {
	f := fixture.New(t, fixture.Options{NoWAL: true})
	enc, err := os.ReadFile(f.Profile.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"SQLite format 3", "CREATE TABLE", "Hello from the fixture"} {
		if bytes.Contains(enc, []byte(needle)) {
			t.Errorf("encrypted database contains %q", needle)
		}
	}
}

func TestKeyForms(t *testing.T) {
	if _, err := sqlcipher.RawHexKey("abcd"); err == nil {
		t.Error("short raw key accepted")
	}
	if _, err := sqlcipher.RawHexKey("zz"); err == nil {
		t.Error("non hexadecimal raw key accepted")
	}
}

// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package fixture builds a fake Session Desktop profile for the tests: a
// small SQLCipher database with a known key, a few conversations of each
// type and encrypted attachments. Every name, id and message in it is made
// up.
package fixture

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // pure Go SQLite driver

	"github.com/Chocapikk/session-export/internal/attach"
	"github.com/Chocapikk/session-export/internal/profile"
	"github.com/Chocapikk/session-export/internal/sqlcipher"
)

// Known values of the fixture.
const (
	KeyHex           = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"
	AttachmentKeyHex = "a0a1a2a3a4a5a6a7a8a9aaabacadaeafb0b1b2b3b4b5b6b7b8b9babbbcbdbebf"
	DefaultSchema    = 58

	AliceName     = "Alice Example"
	SamName       = "Sam Example" // two different contacts share this name
	GroupName     = "Fixture Group"
	CommunityName = "Example Community"
	CommunityID   = "http://community.example/fixture-room"

	// BaseTime is the timestamp of the first message, in milliseconds.
	BaseTime = int64(1767268800000) // 2026-01-01T12:00:00Z
)

// PictureBytes is the plaintext of the attachment "picture.png". It is not a
// real image, only recognisable bytes.
var PictureBytes = []byte("\x89PNG\r\n\x1a\nfixture picture, not a real image\n")

// VoiceBytes is the plaintext of the voice message attachment.
var VoiceBytes = []byte("fixture voice message, not real audio\n")

// ID derives a fake 66 character id from a prefix and a seed.
func ID(prefix, seed string) string {
	sum := sha256.Sum256([]byte("fixture:" + seed))
	return prefix + hex.EncodeToString(sum[:])
}

// Fake ids of the fixture.
var (
	OurID         = ID("05", "me")
	AliceID       = ID("05", "alice")
	Sam1ID        = ID("05", "sam-1")
	Sam2ID        = ID("05", "sam-2")
	EmptyID       = ID("05", "nobody")
	GroupID       = ID("03", "group")
	LegacyGroupID = ID("05", "legacy-group")
	BlindedID     = ID("15", "community-member")
)

// Options changes what Build produces.
type Options struct {
	// Password protects the profile the way Session does: the database is
	// keyed with the password and config.json keeps an unrelated key.
	Password string
	// SchemaVersion overrides the schema version (0 means DefaultSchema).
	SchemaVersion int
	// NoWAL writes a fully checkpointed database. By default the last
	// messages only exist in the write-ahead log, together with a frame of an
	// unfinished transaction that readers must ignore.
	NoWAL bool
	// DropColumn removes a column ("table.column") to simulate a schema the
	// tool does not know.
	DropColumn string
}

// Fixture is a built fake profile.
type Fixture struct {
	Profile profile.Profile
	opts    Options
	work    string // private directory holding the plain databases
	key     sqlcipher.Key
	nextSeq int64
}

const schema = `
CREATE TABLE loki_schema (id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, version INTEGER);
CREATE TABLE items (id STRING PRIMARY KEY ASC, json TEXT);
CREATE TABLE conversations (
	id STRING PRIMARY KEY ASC,
	active_at INTEGER,
	type STRING,
	members TEXT,
	left INTEGER,
	nickname TEXT,
	displayNameInProfile TEXT,
	priority INTEGER DEFAULT 0,
	isApproved BOOLEAN,
	didApproveMe BOOLEAN
);
CREATE TABLE messages (
	id STRING UNIQUE,
	json TEXT,
	unread INTEGER,
	expires_at INTEGER,
	sent INTEGER,
	sent_at INTEGER,
	conversationId STRING,
	received_at INTEGER,
	source STRING,
	hasAttachments INTEGER,
	type STRING,
	body TEXT,
	serverId INTEGER,
	serverTimestamp INTEGER,
	flags INTEGER,
	isDeleted BOOLEAN
);
CREATE INDEX messages_conversation ON messages (conversationId, sent_at);
`

// Build creates a fake profile in profileDir. workDir must be a separate
// private directory; it keeps the plain databases used to build the profile.
func Build(profileDir, workDir string, opts Options) (*Fixture, error) {
	if opts.SchemaVersion == 0 {
		opts.SchemaVersion = DefaultSchema
	}
	f := &Fixture{Profile: profile.Profile{Dir: profileDir}, opts: opts, work: workDir}
	for _, d := range []string{filepath.Join(profileDir, "sql"), f.Profile.AttachmentsDir(), workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}

	cfg := map[string]any{"key": KeyHex}
	if opts.Password != "" {
		cfg["dbHasPassword"] = true
		f.key = profile.PasswordKey(opts.Password)
	} else {
		f.key = profile.PasswordKey(KeyHex)
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(f.Profile.ConfigPath(), data, 0o600); err != nil {
		return nil, err
	}

	if err := os.WriteFile(f.basePath(), emptyDatabase(), 0o600); err != nil {
		return nil, err
	}
	if err := f.withDB(f.basePath(), f.populateBase); err != nil {
		return nil, err
	}
	if err := copyFile(f.basePath(), f.currentPath()); err != nil {
		return nil, err
	}
	if err := f.withDB(f.currentPath(), f.populateRecent); err != nil {
		return nil, err
	}
	if err := f.writeAttachments(); err != nil {
		return nil, err
	}
	return f, f.encrypt()
}

func (f *Fixture) basePath() string    { return filepath.Join(f.work, "base.sqlite") }
func (f *Fixture) currentPath() string { return filepath.Join(f.work, "current.sqlite") }

// emptyDatabase returns a valid empty SQLite database of one 4096 byte page
// with 80 reserved bytes at the end of each page, which is the layout
// SQLCipher needs for its IV and HMAC. SQLite keeps that layout for every
// page it adds later.
func emptyDatabase() []byte {
	const reserved = 80
	p := make([]byte, sqlcipher.PageSize)
	copy(p, "SQLite format 3\x00")
	binary.BigEndian.PutUint16(p[16:], sqlcipher.PageSize)
	p[18], p[19] = 1, 1 // rollback journal
	p[20] = reserved
	p[21], p[22], p[23] = 64, 32, 32      // payload fractions, fixed by the format
	binary.BigEndian.PutUint32(p[24:], 1) // file change counter
	binary.BigEndian.PutUint32(p[28:], 1) // size in pages
	binary.BigEndian.PutUint32(p[44:], 4) // schema format
	binary.BigEndian.PutUint32(p[56:], 1) // UTF-8
	binary.BigEndian.PutUint32(p[92:], 1) // version-valid-for
	binary.BigEndian.PutUint32(p[96:], 3046000)
	// Page 1 holds the root of the schema table: an empty leaf table b-tree.
	p[100] = 0x0d
	binary.BigEndian.PutUint16(p[105:], sqlcipher.PageSize-reserved)
	return p
}

func (f *Fixture) withDB(path string, fn func(*sql.Tx) error) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	var check string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return fmt.Errorf("fixture database is corrupt: %s", check)
	}
	return db.Close()
}

// Msg describes a fake message.
type Msg struct {
	Conv     string
	Outgoing bool
	Source   string // defaults to our id (outgoing) or the conversation id
	Body     string
	Deleted  bool
	JSON     map[string]any // extra fields of the JSON column
}

func (f *Fixture) insert(tx *sql.Tx, m Msg) error {
	f.nextSeq++
	sentAt := BaseTime + f.nextSeq*60_000
	kind, sent := "incoming", 0
	source := m.Source
	if m.Outgoing {
		kind, sent = "outgoing", 1
		if source == "" {
			source = OurID
		}
	} else if source == "" {
		source = m.Conv
	}
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextSeq)
	doc := map[string]any{
		"id": id, "conversationId": m.Conv, "type": kind, "source": source,
		"body": m.Body, "sent_at": sentAt, "received_at": sentAt + 500,
	}
	for k, v := range m.JSON {
		doc[k] = v
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, hasAtt := m.JSON["attachments"]
	var deleted any
	if m.Deleted {
		deleted = 1
	}
	_, err = tx.Exec(`INSERT INTO messages
		(id, json, unread, sent, sent_at, conversationId, received_at, source, hasAttachments, type, body, isDeleted)
		VALUES (?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, string(raw), sent, sentAt, m.Conv, sentAt+500, source, hasAtt, kind, m.Body, deleted)
	return err
}

func item(tx *sql.Tx, id string, value any) error {
	raw, err := json.Marshal(map[string]any{"id": id, "value": value})
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO items (id, json) VALUES (?, ?)", id, string(raw))
	return err
}

// Attachment paths inside attachments.noindex.
const (
	picturePath = "ab/abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	voicePath   = "cd/cdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789ab"
	absentPath  = "ef/ef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcd"
	corruptPath = "01/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func (f *Fixture) populateBase(tx *sql.Tx) error {
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	for v := 0; v <= f.opts.SchemaVersion; v++ {
		if _, err := tx.Exec("INSERT INTO loki_schema (version) VALUES (?)", v); err != nil {
			return err
		}
	}
	if err := item(tx, "number_id", OurID+".1"); err != nil {
		return err
	}
	if err := item(tx, "local_attachment_encrypted_key", AttachmentKeyHex); err != nil {
		return err
	}

	convs := []struct{ id, kind, nickname, name string }{
		{AliceID, "private", "", AliceName},
		{Sam1ID, "private", "", SamName},
		{Sam2ID, "private", SamName, "Another Profile Name"},
		{OurID, "private", "", "Fixture Owner"},
		{EmptyID, "private", "", "Nobody Example"},
		{BlindedID, "private", "", "Community Member"},
		{GroupID, "groupv2", "", GroupName},
		{LegacyGroupID, "group", "", "Legacy Fixture Group"},
		{CommunityID, "group", "", CommunityName},
	}
	for _, c := range convs {
		if _, err := tx.Exec(`INSERT INTO conversations (id, active_at, type, nickname, displayNameInProfile)
			VALUES (?, ?, ?, NULLIF(?, ''), ?)`, c.id, BaseTime, c.kind, c.nickname, c.name); err != nil {
			return err
		}
	}

	msgs := []Msg{
		{Conv: AliceID, Body: "Hello from the fixture."},
		{Conv: AliceID, Outgoing: true, Body: "A reply on\ntwo lines."},
		{Conv: AliceID, Body: "Here is a picture.", JSON: map[string]any{
			"attachments": []map[string]any{{
				"path": picturePath, "fileName": "picture.png",
				"contentType": "image/png", "size": len(PictureBytes),
			}},
		}},
		{Conv: AliceID, Outgoing: true, Body: "Nice one.", JSON: map[string]any{
			"quote":  map[string]any{"author": AliceID, "timestamp": BaseTime + 3*60_000},
			"reacts": map[string]any{"👍": map[string]any{"count": 1, "index": 0, "senders": []string{AliceID}}},
		}},
		{Conv: AliceID, JSON: map[string]any{
			"attachments": []map[string]any{{
				"path": voicePath, "contentType": "audio/mpeg",
				"size": len(VoiceBytes), "flags": 1,
			}},
		}},
		{Conv: AliceID, JSON: map[string]any{"callNotificationType": "missed-call"}},
		{Conv: AliceID, Body: "Look at https://example.org/page", JSON: map[string]any{
			"preview": []map[string]any{{"url": "https://example.org/page", "title": "Example page"}},
		}},
		{Conv: AliceID, Body: "Not downloaded yet.", JSON: map[string]any{
			"attachments": []map[string]any{{
				"path": absentPath, "fileName": "later.pdf",
				"contentType": "application/pdf", "size": 12345,
			}},
		}},
		{Conv: AliceID, Body: "Damaged file.", JSON: map[string]any{
			"attachments": []map[string]any{{
				"path": corruptPath, "fileName": "damaged.bin",
				"contentType": "application/octet-stream", "size": 64,
			}},
		}},
		{Conv: AliceID, Deleted: true, Body: ""},
		{Conv: Sam1ID, Body: "First Sam here."},
		{Conv: Sam2ID, Body: "Second Sam here."},
		{Conv: OurID, Outgoing: true, Body: "A note to myself."},
		{Conv: GroupID, Source: AliceID, Body: "Group message from Alice."},
		{Conv: GroupID, Source: Sam1ID, Body: "Group message from Sam."},
		{Conv: GroupID, Outgoing: true, Body: "Group message from me."},
		{Conv: GroupID, Source: AliceID, JSON: map[string]any{"group_update": map[string]any{"name": GroupName}}},
		{Conv: LegacyGroupID, Source: AliceID, Body: "Legacy group message."},
		{Conv: CommunityID, Source: BlindedID, Body: "Community message."},
		{Conv: CommunityID, Outgoing: true, Body: "My community message."},
	}
	for _, m := range msgs {
		if err := f.insert(tx, m); err != nil {
			return err
		}
	}
	if f.opts.DropColumn != "" {
		table, column, _ := strings.Cut(f.opts.DropColumn, ".")
		if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", table, column)); err != nil {
			return err
		}
	}
	return nil
}

// populateRecent adds the messages that, by default, only exist in the
// write-ahead log. There are enough of them to grow the database by several
// pages.
func (f *Fixture) populateRecent(tx *sql.Tx) error {
	for i := 1; i <= 40; i++ {
		body := fmt.Sprintf("Recent message %02d. %s", i, filler)
		if err := f.insert(tx, Msg{Conv: AliceID, Outgoing: i%2 == 0, Body: body}); err != nil {
			return err
		}
	}
	return nil
}

const filler = "Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod " +
	"tempor incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis " +
	"nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat."

func (f *Fixture) writeAttachments() error {
	key, _ := hex.DecodeString(AttachmentKeyHex)
	files := map[string][]byte{picturePath: PictureBytes, voicePath: VoiceBytes}
	for rel, plain := range files {
		enc, err := attach.Encrypt(key, plain)
		if err != nil {
			return err
		}
		if err := f.writeAttachmentFile(rel, enc); err != nil {
			return err
		}
	}
	// A file that is not a valid encrypted attachment.
	return f.writeAttachmentFile(corruptPath, make([]byte, 64))
}

func (f *Fixture) writeAttachmentFile(rel string, data []byte) error {
	path := filepath.Join(f.Profile.AttachmentsDir(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// encrypt writes the encrypted database of the profile from the plain ones.
func (f *Fixture) encrypt() error {
	db := f.Profile.DBPath()
	os.Remove(f.Profile.WALPath())
	if f.opts.NoWAL {
		return sqlcipher.EncryptFile(f.currentPath(), db, f.key)
	}
	return sqlcipher.EncryptFileWithWAL(f.basePath(), f.currentPath(), db, f.Profile.WALPath(), f.key, true)
}

// AddMessage adds a message to the profile, as if Session had received or
// sent it since the last export.
func (f *Fixture) AddMessage(m Msg) error {
	if err := f.withDB(f.currentPath(), func(tx *sql.Tx) error { return f.insert(tx, m) }); err != nil {
		return err
	}
	return f.encrypt()
}

// DeleteLastMessage removes the newest message of a conversation.
func (f *Fixture) DeleteLastMessage(conv string) error {
	err := f.withDB(f.currentPath(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM messages WHERE id =
			(SELECT id FROM messages WHERE conversationId = ? ORDER BY sent_at DESC LIMIT 1)`, conv)
		return err
	})
	if err != nil {
		return err
	}
	return f.encrypt()
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

// TB is the part of testing.TB that New needs.
type TB interface {
	Helper()
	TempDir() string
	Fatalf(format string, args ...any)
}

// New builds a fixture in temporary directories owned by the test.
func New(t TB, opts Options) *Fixture {
	t.Helper()
	f, err := Build(filepath.Join(t.TempDir(), "Session"), t.TempDir(), opts)
	if err != nil {
		t.Fatalf("build fixture: %v", err)
	}
	return f
}

// Key returns the key that opens the database of the fixture.
func (f *Fixture) Key() sqlcipher.Key { return f.key }

// PlainPath is the path of the plain SQLite database the profile was built
// from, for comparisons.
func (f *Fixture) PlainPath() string { return f.currentPath() }

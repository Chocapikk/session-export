// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package export_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chocapikk/session-export/internal/export"
	"github.com/Chocapikk/session-export/internal/fixture"
	"github.com/Chocapikk/session-export/internal/store"
)

type env struct {
	t   *testing.T
	f   *fixture.Fixture
	out string
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Setenv("TMPDIR", t.TempDir())
	return &env{
		t:   t,
		f:   fixture.New(t, fixture.Options{}),
		out: filepath.Join(t.TempDir(), "export"),
		now: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
	}
}

// run exports the selected conversations (all those with messages when no
// query is given). Each run happens one minute after the previous one.
func (e *env) run(mod func(*export.Options), queries ...string) []export.Result {
	e.t.Helper()
	st, err := store.Open(e.f.Profile, e.f.Key())
	if err != nil {
		e.t.Fatal(err)
	}
	defer st.Close()
	convs, err := st.Conversations()
	if err != nil {
		e.t.Fatal(err)
	}
	var selected []store.Conversation
	if len(queries) == 0 {
		for _, c := range convs {
			if c.MessageCount > 0 {
				selected = append(selected, c)
			}
		}
	} else if selected, err = export.Select(convs, queries); err != nil {
		e.t.Fatal(err)
	}
	e.now = e.now.Add(time.Minute)
	now := e.now
	opt := export.Options{
		OutDir: e.out, JSON: true, Text: true, Attachments: true,
		AttachmentsDir: e.f.Profile.AttachmentsDir(),
		Now:            func() time.Time { return now },
	}
	if mod != nil {
		mod(&opt)
	}
	ex, err := export.New(st, opt)
	if err != nil {
		e.t.Fatal(err)
	}
	results, err := ex.Run(context.Background(), selected)
	if err != nil {
		e.t.Fatal(err)
	}
	return results
}

// files maps every path under the output directory to its modification time.
func (e *env) files() map[string]time.Time {
	e.t.Helper()
	out := map[string]time.Time{}
	err := filepath.WalkDir(e.out, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e.out, path)
		out[rel] = info.ModTime()
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			e.t.Errorf("%s has mode %v, want %v", rel, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) dir(id, label string) string {
	return filepath.Join(e.out, label+"-"+store.ShortID(id))
}

func (e *env) document(dir string) export.Document {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "conversation.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	var doc export.Document
	if err := json.Unmarshal(data, &doc); err != nil {
		e.t.Fatal(err)
	}
	return doc
}

func byID(results []export.Result, id string) export.Result {
	for _, r := range results {
		if r.Conversation.ID == id {
			return r
		}
	}
	return export.Result{}
}

func TestExportAll(t *testing.T) {
	e := newEnv(t)
	results := e.run(nil)
	if len(results) != 7 {
		t.Fatalf("exported %d conversations, want 7", len(results))
	}
	for _, r := range results {
		if !r.Changed {
			t.Errorf("%s: not written on the first run", r.Conversation.Label())
		}
	}
	e.files() // checks modes

	alice := e.dir(fixture.AliceID, "Alice_Example")
	doc := e.document(alice)
	if doc.ConvID != fixture.AliceID || doc.Label != fixture.AliceName || doc.Type != "private" ||
		doc.MessageCount != 50 || len(doc.Messages) != 50 || doc.ExportedAt != "2026-02-01T10:01:00.000Z" {
		t.Errorf("document header: %+v", doc)
	}
	first, second := doc.Messages[0], doc.Messages[1]
	if first.Direction != "in" || first.Author != fixture.AliceID || first.AuthorName != fixture.AliceName ||
		first.Body != "Hello from the fixture." || first.SentAt != "2026-01-01T12:01:00.000Z" ||
		first.ReceivedAt != "2026-01-01T12:01:00.500Z" {
		t.Errorf("first message: %+v", first)
	}
	if second.Direction != "out" || second.Author != fixture.OurID || second.AuthorName != "" {
		t.Errorf("second message: %+v", second)
	}
	if q := doc.Messages[3].Quote; q == nil || q.AuthorName != fixture.AliceName || q.SentAt != doc.Messages[2].SentAt {
		t.Errorf("quote: %+v", q)
	}
	if doc.Messages[5].Event != "call" || !doc.Messages[9].Deleted {
		t.Error("event or deleted flag missing")
	}

	// Attachments: one named file, one voice message without a name, one that
	// is not in the profile and one that cannot be decrypted.
	r := byID(results, fixture.AliceID)
	if r.NewAttachments != 2 || r.MissingAttachments != 1 || r.FailedAttachments != 1 {
		t.Errorf("attachment counters: %+v", r)
	}
	pic := doc.Messages[2].Attachments
	if len(pic) != 1 || pic[0].File != "attachments/1767268980000_picture.png" || pic[0].ContentType != "image/png" {
		t.Fatalf("picture: %+v", pic)
	}
	got, err := os.ReadFile(filepath.Join(alice, filepath.FromSlash(pic[0].File)))
	if err != nil || !bytes.Equal(got, fixture.PictureBytes) {
		t.Errorf("picture round trip failed: %v", err)
	}
	voice := doc.Messages[4].Attachments
	if len(voice) != 1 || voice[0].File != "attachments/1767269100000_voice-message-1.mp3" || !voice[0].Voice {
		t.Fatalf("voice message: %+v", voice)
	}
	got, err = os.ReadFile(filepath.Join(alice, filepath.FromSlash(voice[0].File)))
	if err != nil || !bytes.Equal(got, fixture.VoiceBytes) {
		t.Errorf("voice round trip failed: %v", err)
	}
	if a := doc.Messages[7].Attachments; len(a) != 1 || a[0].File != "" || a[0].Name != "later.pdf" {
		t.Errorf("absent attachment: %+v", a)
	}
	if a := doc.Messages[8].Attachments; len(a) != 1 || a[0].File != "" {
		t.Errorf("damaged attachment: %+v", a)
	}

	if list, _ := os.ReadDir(filepath.Join(alice, "attachments")); len(list) != 2 {
		t.Errorf("%d files in attachments, want 2: a failed decryption must leave nothing", len(list))
	}

	text, err := os.ReadFile(filepath.Join(alice, "conversation.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Conversation: Alice Example\n",
		"[2026-01-01 12:01:00 UTC] Alice Example:\n  Hello from the fixture.\n",
		"[2026-01-01 12:02:00 UTC] Me:\n  A reply on\n  two lines.\n",
		"  [attachment: attachments/1767268980000_picture.png (image/png, ",
		"  [reply to Alice Example, message of 2026-01-01 12:03:00 UTC]\n",
		"  [reactions: 👍 x1]\n",
		"  [voice message: attachments/1767269100000_voice-message-1.mp3 (audio/mpeg, ",
		"  [call: missed-call]\n",
		"  [link: Example page <https://example.org/page>]\n",
		"  [attachment: later.pdf, not exported (application/pdf, 12345 bytes)]\n",
		"  [deleted]\n",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("text view lacks %q", want)
		}
	}

	// Two contacts with the same name get two directories.
	for _, id := range []string{fixture.Sam1ID, fixture.Sam2ID} {
		if d := e.document(e.dir(id, "Sam_Example")); d.ConvID != id || d.MessageCount != 1 {
			t.Errorf("Sam directory for %s: %+v", id, d)
		}
	}

	types := map[string]string{}
	for _, r := range results {
		types[r.Conversation.ID] = e.document(r.Dir).Type
	}
	for id, want := range map[string]string{
		fixture.OurID: "note_to_self", fixture.GroupID: "group",
		fixture.LegacyGroupID: "group", fixture.CommunityID: "community",
	} {
		if types[id] != want {
			t.Errorf("type of %s: %q, want %q", id, types[id], want)
		}
	}
	group := e.document(e.dir(fixture.GroupID, "Fixture_Group"))
	if group.Messages[1].Author != fixture.Sam1ID || group.Messages[1].AuthorName != fixture.SamName ||
		group.Messages[2].Direction != "out" {
		t.Errorf("group authors: %+v", group.Messages[:3])
	}
}

func TestExportOne(t *testing.T) {
	e := newEnv(t)
	results := e.run(nil, "fixture group")
	if len(results) != 1 || results[0].Conversation.ID != fixture.GroupID {
		t.Fatalf("results: %+v", results)
	}
	if got := len(e.files()); got != 4 { // root, directory, two files
		t.Errorf("%d entries written, want 4", got)
	}
}

func TestSecondRunWritesNothing(t *testing.T) {
	e := newEnv(t)
	e.run(nil)
	before := e.files()
	for _, r := range e.run(nil) {
		if r.Wrote() {
			t.Errorf("%s: written again without any change", r.Conversation.Label())
		}
	}
	after := e.files()
	if len(after) != len(before) {
		t.Fatalf("%d entries after, %d before", len(after), len(before))
	}
	for path, mtime := range before {
		if !after[path].Equal(mtime) {
			t.Errorf("%s was rewritten", path)
		}
	}
}

func TestSecondRunAfterNewMessage(t *testing.T) {
	e := newEnv(t)
	e.run(nil)
	before := e.files()
	if err := e.f.AddMessage(fixture.Msg{Conv: fixture.Sam1ID, Body: "One more."}); err != nil {
		t.Fatal(err)
	}
	results := e.run(nil)
	for _, r := range results {
		if want := r.Conversation.ID == fixture.Sam1ID; r.Changed != want {
			t.Errorf("%s: changed=%v, want %v", r.Conversation.Label(), r.Changed, want)
		}
	}
	sam := e.dir(fixture.Sam1ID, "Sam_Example")
	doc := e.document(sam)
	if doc.MessageCount != 2 || doc.Messages[1].Body != "One more." || doc.ExportedAt != "2026-02-01T10:02:00.000Z" {
		t.Errorf("document after the new message: %+v", doc)
	}
	rel, _ := filepath.Rel(e.out, sam)
	for path, mtime := range e.files() {
		inSam := strings.HasPrefix(path, rel+string(filepath.Separator))
		if old, ok := before[path]; ok && !inSam && path != rel && path != "." && !old.Equal(mtime) {
			t.Errorf("%s was rewritten although it did not change", path)
		}
	}
}

// The export mirrors the database: a message removed in Session is absent
// from the next export.
func TestDeletedMessageDisappears(t *testing.T) {
	e := newEnv(t)
	e.run(nil, fixture.GroupID)
	if err := e.f.DeleteLastMessage(fixture.GroupID); err != nil {
		t.Fatal(err)
	}
	results := e.run(nil, fixture.GroupID)
	if !results[0].Changed {
		t.Error("not rewritten after a deletion")
	}
	if doc := e.document(results[0].Dir); doc.MessageCount != 3 || len(doc.Messages) != 3 {
		t.Errorf("%d messages after the deletion, want 3", doc.MessageCount)
	}
}

func TestArchiveOnlyWhenChanged(t *testing.T) {
	e := newEnv(t)
	archive := func(o *export.Options) { o.Archive = true }
	dir := filepath.Join(e.dir(fixture.Sam1ID, "Sam_Example"), "archive")
	count := func() int {
		list, _ := os.ReadDir(dir)
		return len(list)
	}
	e.run(archive, fixture.Sam1ID)
	if count() != 1 {
		t.Fatalf("%d snapshots after the first run, want 1", count())
	}
	e.run(archive, fixture.Sam1ID)
	if count() != 1 {
		t.Fatalf("%d snapshots after an unchanged run, want 1", count())
	}
	if err := e.f.AddMessage(fixture.Msg{Conv: fixture.Sam1ID, Body: "One more."}); err != nil {
		t.Fatal(err)
	}
	e.run(archive, fixture.Sam1ID)
	if count() != 2 {
		t.Fatalf("%d snapshots after a change, want 2", count())
	}
	if _, err := os.Stat(filepath.Join(dir, "20260201-100300.json")); err != nil {
		t.Errorf("snapshot name: %v", err)
	}
	e.files() // checks modes
}

func TestOptions(t *testing.T) {
	e := newEnv(t)
	results := e.run(func(o *export.Options) { o.Attachments = false; o.Text = false }, fixture.AliceID)
	files := e.files()
	if len(files) != 3 || results[0].NewAttachments != 0 {
		t.Errorf("JSON only, no attachments: %d entries, %+v", len(files), results[0])
	}
	if a := e.document(results[0].Dir).Messages[2].Attachments; len(a) != 1 || a[0].File != "" || a[0].Name != "picture.png" {
		t.Errorf("attachment metadata without export: %+v", a)
	}

	e = newEnv(t)
	since := time.UnixMilli(fixture.BaseTime + 11*60_000)
	results = e.run(func(o *export.Options) { o.Since = since }, fixture.AliceID)
	if results[0].Messages != 40 {
		t.Errorf("since: %d messages, want 40", results[0].Messages)
	}

	// Text only: still incremental.
	e = newEnv(t)
	textOnly := func(o *export.Options) { o.JSON = false }
	if r := e.run(textOnly, fixture.GroupID); !r[0].Changed {
		t.Error("text only: nothing written on the first run")
	}
	if r := e.run(textOnly, fixture.GroupID); r[0].Wrote() {
		t.Error("text only: written again without any change")
	}
}

func TestSelect(t *testing.T) {
	e := newEnv(t)
	st, err := store.Open(e.f.Profile, e.f.Key())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	convs, _ := st.Conversations()

	for query, want := range map[string]string{
		fixture.AliceID[:8]:                fixture.AliceID,
		strings.ToUpper(fixture.Sam2ID):    fixture.Sam2ID,
		"alice example":                    fixture.AliceID,
		"EXAMPLE COMM":                     fixture.CommunityID,
		store.ShortID(fixture.CommunityID): fixture.CommunityID,
		"Legacy":                           fixture.LegacyGroupID,
	} {
		got, err := export.Select(convs, []string{query})
		if err != nil || len(got) != 1 || got[0].ID != want {
			t.Errorf("Select(%q) = %v, %v", query, got, err)
		}
	}

	_, err = export.Select(convs, []string{"sam example"})
	var amb *export.AmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatalf("ambiguous name: got %v", err)
	}
	for _, id := range []string{fixture.Sam1ID, fixture.Sam2ID} {
		if !strings.Contains(err.Error(), store.ShortID(id)) {
			t.Errorf("the error does not list candidate %s: %v", store.ShortID(id), err)
		}
	}
	if _, err := export.Select(convs, []string{"no such conversation"}); err == nil {
		t.Error("unknown selector accepted")
	}
	if got, _ := export.Select(convs, []string{fixture.AliceID, "alice example"}); len(got) != 1 {
		t.Errorf("duplicates not merged: %d", len(got))
	}
}

// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package store_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/Chocapikk/session-export/internal/fixture"
	"github.com/Chocapikk/session-export/internal/sqlcipher"
	"github.com/Chocapikk/session-export/internal/store"
)

// isolateTemp points the temporary directory at a fresh one and returns it,
// so that a test can check what the code left behind.
func isolateTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// treeDigest summarises names, sizes, modification times and contents.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v %d", path, info.Mode(), info.ModTime().UnixNano())
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += fmt.Sprintf(" %x", sha256.Sum256(data))
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return fmt.Sprint(lines)
}

func TestOpenReadsEveryConversationType(t *testing.T) {
	tmp := isolateTemp(t)
	f := fixture.New(t, fixture.Options{})
	before := treeDigest(t, f.Profile.Dir)

	st, err := store.Open(f.Profile, f.Key())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st.OurID != fixture.OurID || st.SchemaVersion != fixture.DefaultSchema {
		t.Errorf("OurID or SchemaVersion wrong: %q %d", st.OurID, st.SchemaVersion)
	}
	convs, err := st.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		kind  string
		count int
	}{
		fixture.AliceID:       {store.TypePrivate, 50},
		fixture.Sam1ID:        {store.TypePrivate, 1},
		fixture.Sam2ID:        {store.TypePrivate, 1},
		fixture.OurID:         {store.TypeNoteToSelf, 1},
		fixture.EmptyID:       {store.TypePrivate, 0},
		fixture.BlindedID:     {store.TypePrivate, 0},
		fixture.GroupID:       {store.TypeGroup, 4},
		fixture.LegacyGroupID: {store.TypeGroup, 1},
		fixture.CommunityID:   {store.TypeCommunity, 2},
	}
	if len(convs) != len(want) {
		t.Errorf("got %d conversations, want %d", len(convs), len(want))
	}
	for _, c := range convs {
		w, ok := want[c.ID]
		if !ok {
			t.Errorf("unexpected conversation %s", c.ID)
			continue
		}
		if c.Type != w.kind || c.MessageCount != w.count {
			t.Errorf("%s: got %s/%d, want %s/%d", c.Label(), c.Type, c.MessageCount, w.kind, w.count)
		}
		if (c.MessageCount == 0) != c.LastMessage.IsZero() {
			t.Errorf("%s: last message time inconsistent with count", c.Label())
		}
	}

	msgs, err := st.Messages(fixture.GroupID, store.Conversation{}.LastMessage)
	if err != nil {
		t.Fatal(err)
	}
	authors := []string{fixture.AliceID, fixture.Sam1ID, fixture.OurID, fixture.AliceID}
	if len(msgs) != len(authors) {
		t.Fatalf("group: %d messages", len(msgs))
	}
	for i, m := range msgs {
		if m.Source != authors[i] {
			t.Errorf("group message %d: author %s", i, m.Source)
		}
	}
	if !msgs[2].Outgoing || msgs[0].Outgoing || msgs[3].Event != "group_update" {
		t.Error("group: direction or event wrong")
	}

	msgs, err = st.Messages(fixture.AliceID, store.Conversation{}.LastMessage)
	if err != nil {
		t.Fatal(err)
	}
	if a := msgs[2].Attachments; len(a) != 1 || a[0].FileName != "picture.png" || a[0].Voice {
		t.Errorf("picture attachment: %+v", a)
	}
	if q := msgs[3].Quote; q == nil || q.Author != fixture.AliceID || !q.SentAt.Equal(msgs[2].SentAt) {
		t.Errorf("quote: %+v", q)
	}
	if r := msgs[3].Reactions; len(r) != 1 || r[0].Emoji != "👍" || r[0].Count != 1 {
		t.Errorf("reactions: %+v", r)
	}
	if a := msgs[4].Attachments; len(a) != 1 || !a[0].Voice {
		t.Errorf("voice attachment: %+v", a)
	}
	if msgs[5].Event != "call" || msgs[5].EventDetail != "missed-call" {
		t.Errorf("call event: %q %q", msgs[5].Event, msgs[5].EventDetail)
	}
	if p := msgs[6].Previews; len(p) != 1 || p[0].Title != "Example page" {
		t.Errorf("link preview: %+v", p)
	}
	if !msgs[9].Deleted {
		t.Error("deleted flag not read")
	}

	recent, err := st.Messages(fixture.AliceID, msgs[10].SentAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 40 {
		t.Errorf("since filter: %d messages, want 40", len(recent))
	}

	key, err := st.AttachmentKey()
	if err != nil || len(key) != 32 {
		t.Errorf("attachment key: %v", err)
	}

	if got := entries(t, tmp); len(got) != 1 {
		t.Errorf("expected one working directory while open, got %v", got)
	} else if info, _ := os.Stat(filepath.Join(tmp, got[0])); info.Mode().Perm() != 0o700 {
		t.Errorf("working directory mode %v, want 0700", info.Mode().Perm())
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, tmp); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}
	if treeDigest(t, f.Profile.Dir) != before {
		t.Error("the profile directory was modified")
	}
}

func TestOpenFailuresLeaveNothingBehind(t *testing.T) {
	wrong, _ := sqlcipher.RawHexKey("00000000000000000000000000000000000000000000000000000000000000ff")

	t.Run("wrong key", func(t *testing.T) {
		tmp := isolateTemp(t)
		f := fixture.New(t, fixture.Options{})
		if _, err := store.Open(f.Profile, wrong); !errors.Is(err, store.ErrWrongKey) {
			t.Errorf("got %v", err)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Errorf("left behind: %v", got)
		}
	})

	t.Run("schema version too old", func(t *testing.T) {
		tmp := isolateTemp(t)
		f := fixture.New(t, fixture.Options{SchemaVersion: store.MinSchemaVersion - 1})
		_, err := store.Open(f.Profile, f.Key())
		var se *store.SchemaError
		if !errors.As(err, &se) || se.Version != store.MinSchemaVersion-1 {
			t.Errorf("got %v", err)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Errorf("left behind: %v", got)
		}
	})

	t.Run("missing column", func(t *testing.T) {
		tmp := isolateTemp(t)
		f := fixture.New(t, fixture.Options{
			SchemaVersion: store.MaxCheckedSchemaVersion + 1,
			DropColumn:    "conversations.displayNameInProfile",
		})
		// A newer version is accepted, but never with a missing column.
		_, err := store.Open(f.Profile, f.Key())
		var se *store.SchemaError
		if !errors.As(err, &se) || se.Detail == "" {
			t.Errorf("got %v", err)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Errorf("left behind: %v", got)
		}
	})

	t.Run("missing database", func(t *testing.T) {
		tmp := isolateTemp(t)
		f := fixture.New(t, fixture.Options{})
		os.Remove(f.Profile.DBPath())
		if _, err := store.Open(f.Profile, f.Key()); err == nil {
			t.Error("no error")
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Errorf("left behind: %v", got)
		}
	})
}

func TestShortID(t *testing.T) {
	if got := store.ShortID(fixture.AliceID); got != fixture.AliceID[:10] {
		t.Errorf("hex id: %s", got)
	}
	a, b := store.ShortID(fixture.CommunityID), store.ShortID(fixture.CommunityID+"x")
	if len(a) != 10 || a == b {
		t.Errorf("URL ids: %s %s", a, b)
	}
}

func TestSchemaVersionRange(t *testing.T) {
	for _, tc := range []struct {
		version int
		newer   bool
	}{
		{store.MinSchemaVersion, false},
		{30, false},
		{store.MaxCheckedSchemaVersion, false},
		{store.MaxCheckedSchemaVersion + 1, true},
	} {
		isolateTemp(t)
		f := fixture.New(t, fixture.Options{SchemaVersion: tc.version})
		st, err := store.Open(f.Profile, f.Key())
		if err != nil {
			t.Errorf("version %d: %v", tc.version, err)
			continue
		}
		if st.SchemaVersion != tc.version || st.SchemaNewer != tc.newer {
			t.Errorf("version %d: read %d, newer=%v", tc.version, st.SchemaVersion, st.SchemaNewer)
		}
		if convs, err := st.Conversations(); err != nil || len(convs) != 9 {
			t.Errorf("version %d: %d conversations, %v", tc.version, len(convs), err)
		}
		st.Close()
	}
}

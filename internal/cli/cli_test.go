// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chocapikk/session-export/internal/cli"
	"github.com/Chocapikk/session-export/internal/fixture"
	"github.com/Chocapikk/session-export/internal/store"
)

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Run(context.Background(), args, strings.NewReader(stdin), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// setup builds a fixture and isolates the temporary directory, which must be
// empty again after every command.
func setup(t *testing.T, opts fixture.Options) (f *fixture.Fixture, out string, leftovers func() []string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	f = fixture.New(t, opts)
	return f, filepath.Join(t.TempDir(), "export"), func() []string {
		list, err := os.ReadDir(tmp)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range list {
			names = append(names, e.Name())
		}
		return names
	}
}

func wantFailure(t *testing.T, r result, reason string) {
	t.Helper()
	if r.code == 0 {
		t.Errorf("exit code 0, want a failure")
	}
	if strings.Count(r.stderr, "\n") != 1 || !strings.HasPrefix(r.stderr, "session-export: ") {
		t.Errorf("stderr is not a single line: %q", r.stderr)
	}
	if !strings.Contains(r.stderr, reason) {
		t.Errorf("stderr %q does not contain %q", r.stderr, reason)
	}
}

func TestList(t *testing.T) {
	f, _, leftovers := setup(t, fixture.Options{})
	r := run(t, "", "list", "--profile", f.Profile.Dir)
	if r.code != 0 {
		t.Fatalf("exit code %d: %s", r.code, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 8 { // header and seven conversations with messages
		t.Fatalf("%d lines:\n%s", len(lines), r.stdout)
	}
	if got := strings.Fields(lines[0]); strings.Join(got, " ") != "ID NAME TYPE MESSAGES LAST MESSAGE" {
		t.Errorf("header: %q", lines[0])
	}
	// The most recently active conversation comes first.
	if got := strings.Fields(lines[1]); len(got) != 7 || got[0] != store.ShortID(fixture.AliceID) ||
		got[1]+" "+got[2] != fixture.AliceName || got[3] != "private" || got[4] != "50" {
		t.Errorf("first row: %q", lines[1])
	}
	for _, want := range []string{"note_to_self", "community", "group", fixture.GroupName, fixture.CommunityName} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if strings.Contains(r.stdout, "Nobody Example") || !strings.Contains(r.stderr, "2 conversations without messages") {
		t.Errorf("empty conversations: stdout %q stderr %q", r.stdout, r.stderr)
	}

	r = run(t, "", "list", "--all", "--profile", f.Profile.Dir)
	if !strings.Contains(r.stdout, "Nobody Example") || strings.Count(r.stdout, "\n") != 10 {
		t.Errorf("list --all:\n%s", r.stdout)
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}
}

func TestExportCommand(t *testing.T) {
	f, out, leftovers := setup(t, fixture.Options{})
	r := run(t, "", "export", "--all", "--out", out, "--profile", f.Profile.Dir)
	if r.code != 0 || !strings.Contains(r.stdout, "Exported 7 of 7 conversations (60 messages), 2 new attachments.") {
		t.Fatalf("first run: code %d, %q %q", r.code, r.stdout, r.stderr)
	}
	r = run(t, "", "export", "--all", "--out", out, "--profile", f.Profile.Dir)
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Nothing new: 7 conversations, 60 messages, nothing written.") {
		t.Fatalf("second run: code %d, %q %q", r.code, r.stdout, r.stderr)
	}
	if err := f.AddMessage(fixture.Msg{Conv: fixture.GroupID, Source: fixture.AliceID, Body: "New."}); err != nil {
		t.Fatal(err)
	}
	r = run(t, "", "export", "--all", "--out", out, "--profile", f.Profile.Dir)
	if r.code != 0 || !strings.Contains(r.stdout, "Exported 1 of 7 conversations (61 messages), 0 new attachments.") {
		t.Fatalf("third run: code %d, %q %q", r.code, r.stdout, r.stderr)
	}

	one := filepath.Join(t.TempDir(), "one")
	r = run(t, "", "export", "--conv", fixture.AliceName, "--conv", fixture.GroupID[:6],
		"--out", one, "--profile", f.Profile.Dir, "--format", "json", "--no-attachments")
	if r.code != 0 || !strings.Contains(r.stdout, "Exported 2 of 2 conversations") {
		t.Fatalf("export --conv: code %d, %q %q", r.code, r.stdout, r.stderr)
	}
	if list, _ := filepath.Glob(filepath.Join(one, "*", "*")); len(list) != 2 {
		t.Errorf("export --conv wrote %v", list)
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}
}

func TestFailures(t *testing.T) {
	f, out, leftovers := setup(t, fixture.Options{})
	p := f.Profile.Dir

	wantFailure(t, run(t, ""), "no command")
	wantFailure(t, run(t, "", "frobnicate"), "unknown command")
	if r := run(t, "", "version"); r.code != 0 || r.stdout != "session-export dev\n" {
		t.Errorf("version: code %d, %q", r.code, r.stdout)
	}
	wantFailure(t, run(t, "", "list", "--bogus"), "flag provided but not defined")
	if r := run(t, "", "export", "--help"); r.code != 0 || !strings.Contains(r.stdout, "-archive") || r.stderr != "" {
		t.Errorf("--help: code %d, %q %q", r.code, r.stdout, r.stderr)
	}
	wantFailure(t, run(t, "", "list", "--profile", filepath.Join(t.TempDir(), "absent")), "profile directory not found")
	wantFailure(t, run(t, "", "list", "--profile", t.TempDir()), "no Session database")
	wantFailure(t, run(t, "", "export", "--all", "--profile", p), "--out is required")
	wantFailure(t, run(t, "", "export", "--out", out, "--profile", p), "either --all or --conv")
	wantFailure(t, run(t, "", "export", "--all", "--conv", "x", "--out", out, "--profile", p), "either --all or --conv")
	wantFailure(t, run(t, "", "export", "--all", "--out", out, "--profile", p, "--format", "xml"), "unknown format")
	wantFailure(t, run(t, "", "export", "--all", "--out", out, "--profile", p, "--since", "yesterday"), "invalid --since")
	wantFailure(t, run(t, "", "export", "--all", "--out", filepath.Join(p, "export"), "--profile", p), "must not be inside the Session profile")
	wantFailure(t, run(t, "", "export", "--conv", "nobody at all", "--out", out, "--profile", p), "no conversation matches")
	r := run(t, "", "export", "--conv", fixture.SamName, "--out", out, "--profile", p)
	wantFailure(t, r, "matches several conversations")
	if !strings.Contains(r.stderr, store.ShortID(fixture.Sam1ID)) || !strings.Contains(r.stderr, store.ShortID(fixture.Sam2ID)) {
		t.Errorf("candidates not listed: %q", r.stderr)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a failed command created the output directory")
	}

	// A key that does not open the database.
	cfg := `{"key": "00000000000000000000000000000000000000000000000000000000000000ff"}`
	if err := os.WriteFile(f.Profile.ConfigPath(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	wantFailure(t, run(t, "", "list", "--profile", p), "does not open the database")
	r = run(t, "", "list", "--profile", p, "--debug")
	if r.code == 0 || strings.Count(r.stderr, "\n") != 2 || !strings.Contains(r.stderr, "detail:") {
		t.Errorf("--debug output: %q", r.stderr)
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind after errors: %v", got)
	}
}

func TestSchemaVersions(t *testing.T) {
	// Too old: refused, nothing exported.
	f, out, leftovers := setup(t, fixture.Options{SchemaVersion: store.MinSchemaVersion - 1})
	r := run(t, "", "export", "--all", "--out", out, "--profile", f.Profile.Dir)
	wantFailure(t, r, "database schema version 23 is too old")
	if _, err := os.Stat(out); err == nil {
		t.Error("something was exported from a schema that is too old")
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}

	// Newer than the last checked version: exported, with a warning.
	f, out, leftovers = setup(t, fixture.Options{SchemaVersion: store.MaxCheckedSchemaVersion + 1})
	r = run(t, "", "export", "--all", "--out", out, "--profile", f.Profile.Dir)
	if r.code != 0 || !strings.Contains(r.stdout, "Exported 7 of 7 conversations") {
		t.Errorf("newer schema: code %d, %q %q", r.code, r.stdout, r.stderr)
	}
	if strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, "warning: database schema version 59 is newer") {
		t.Errorf("newer schema warning: %q", r.stderr)
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}
}

func TestPasswordProtectedProfile(t *testing.T) {
	for _, password := range []string{"correct horse battery staple", "abc123"} {
		f, out, leftovers := setup(t, fixture.Options{Password: password})
		p := f.Profile.Dir

		// No terminal and no --password-stdin: refused, nothing is read.
		wantFailure(t, run(t, "", "list", "--profile", p), "protected by a password")
		wantFailure(t, run(t, "wrong password\n", "list", "--profile", p, "--password-stdin"), "wrong password")
		wantFailure(t, run(t, "", "list", "--profile", p, "--password-stdin"), "no password")

		r := run(t, password+"\n", "export", "--all", "--out", out, "--profile", p, "--password-stdin")
		if r.code != 0 || !strings.Contains(r.stdout, "Exported 7 of 7 conversations (60 messages)") {
			t.Errorf("password %q: code %d, %q %q", password, r.code, r.stdout, r.stderr)
		}
		// The password is not written anywhere.
		filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if data, _ := os.ReadFile(path); bytes.Contains(data, []byte(password)) {
					t.Errorf("%s contains the password", path)
				}
			}
			return nil
		})
		if got := leftovers(); len(got) != 0 {
			t.Errorf("working copy left behind: %v", got)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestWatch(t *testing.T) {
	f, out, leftovers := setup(t, fixture.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	done := make(chan int)
	go func() {
		done <- cli.Run(ctx, []string{"watch", "--conv", fixture.GroupID, "--out", out,
			"--profile", f.Profile.Dir, "--interval", "1"}, strings.NewReader(""), &stdout, &stderr)
	}()
	waitFor := func(text string, times int) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for strings.Count(stdout.String(), text) < times {
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %q x%d in:\n%s\n%s", text, times, stdout.String(), stderr.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitFor("Exported 1 of 1 conversations (4 messages)", 1)

	// Nothing changes for more than two intervals: no new export.
	time.Sleep(2500 * time.Millisecond)
	if n := strings.Count(stdout.String(), "conversations"); n != 1 {
		t.Errorf("%d exports while the database did not change, want 1:\n%s", n, stdout.String())
	}

	if err := f.AddMessage(fixture.Msg{Conv: fixture.GroupID, Source: fixture.AliceID, Body: "New."}); err != nil {
		t.Fatal(err)
	}
	waitFor("Exported 1 of 1 conversations (5 messages)", 1)

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d after an interruption: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watch did not stop")
	}
	if !strings.Contains(stdout.String(), "Stopped.") {
		t.Errorf("no stop message:\n%s", stdout.String())
	}
	if got := leftovers(); len(got) != 0 {
		t.Errorf("working copy left behind: %v", got)
	}
}

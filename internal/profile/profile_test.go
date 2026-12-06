// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package profile_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Chocapikk/session-export/internal/fixture"
	"github.com/Chocapikk/session-export/internal/profile"
)

func TestLocate(t *testing.T) {
	f := fixture.New(t, fixture.Options{})
	if p, err := profile.Locate(f.Profile.Dir); err != nil || p.Dir != f.Profile.Dir {
		t.Errorf("explicit directory: %v", err)
	}
	if _, err := profile.Locate(filepath.Join(t.TempDir(), "absent")); err == nil ||
		!strings.Contains(err.Error(), "profile directory not found") {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := profile.Locate(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no Session database") {
		t.Errorf("directory without a database: %v", err)
	}

	// Default location, through XDG_CONFIG_HOME on Linux.
	if len(profile.Candidates()) == 0 {
		t.Fatal("no default location")
	}
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("HOME", t.TempDir())
	if _, err := profile.Locate(""); err == nil {
		t.Error("found a profile in an empty home")
	}
	if runtime.GOOS == "linux" {
		if err := os.Rename(f.Profile.Dir, filepath.Join(config, "Session")); err != nil {
			t.Fatal(err)
		}
		if p, err := profile.Locate(""); err != nil || p.Dir != filepath.Join(config, "Session") {
			t.Errorf("default location: %v", err)
		}
	}
}

func TestDatabaseKey(t *testing.T) {
	plain := fixture.New(t, fixture.Options{})
	asked := false
	ask := func() (string, error) { asked = true; return "x", nil }
	if _, err := plain.Profile.DatabaseKey(ask); err != nil || asked {
		t.Errorf("profile without password: err=%v asked=%v", err, asked)
	}

	protected := fixture.New(t, fixture.Options{Password: "a password"})
	if _, err := protected.Profile.DatabaseKey(nil); err != profile.ErrPasswordRequired {
		t.Errorf("protected profile without a way to ask: %v", err)
	}
	if _, err := protected.Profile.DatabaseKey(ask); err != nil || !asked {
		t.Errorf("protected profile: err=%v asked=%v", err, asked)
	}
	if _, err := protected.Profile.DatabaseKey(func() (string, error) { return "", nil }); err == nil {
		t.Error("empty password accepted")
	}

	if err := os.WriteFile(plain.Profile.ConfigPath(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Profile.DatabaseKey(nil); err == nil {
		t.Error("config.json without a key accepted")
	}
}

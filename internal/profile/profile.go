// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package profile locates a Session Desktop profile directory and works out
// the database key from it.
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/Chocapikk/session-export/internal/sqlcipher"
)

// Profile is a Session Desktop profile directory.
type Profile struct {
	Dir string
}

// Config is the part of config.json that matters to the tool.
type Config struct {
	Key           string `json:"key"`
	DBHasPassword bool   `json:"dbHasPassword"`
}

// ErrPasswordRequired means the profile is protected by a password and none
// could be asked for.
var ErrPasswordRequired = errors.New("this profile is protected by a password")

// DBPath is the path of the encrypted database.
func (p Profile) DBPath() string { return filepath.Join(p.Dir, "sql", "db.sqlite") }

// WALPath is the path of the write-ahead log of the database.
func (p Profile) WALPath() string { return p.DBPath() + "-wal" }

// ConfigPath is the path of config.json.
func (p Profile) ConfigPath() string { return filepath.Join(p.Dir, "config.json") }

// AttachmentsDir is the directory that holds the encrypted attachments.
func (p Profile) AttachmentsDir() string { return filepath.Join(p.Dir, "attachments.noindex") }

// Candidates returns the default profile locations for the current system,
// most likely first.
func Candidates() []string {
	home, _ := os.UserHomeDir()
	var out []string
	add := func(parts ...string) {
		if parts[0] != "" {
			out = append(out, filepath.Join(parts...))
		}
	}
	switch runtime.GOOS {
	case "darwin":
		add(home, "Library", "Application Support", "Session")
	case "windows":
		add(os.Getenv("APPDATA"), "Session")
	default:
		add(os.Getenv("XDG_CONFIG_HOME"), "Session")
		add(home, ".config", "Session")
		// Sandboxed packages keep their own configuration directory.
		add(home, ".var", "app", "network.loki.Session", "config", "Session")
		add(home, "snap", "session-desktop", "current", ".config", "Session")
	}
	return out
}

// Locate returns the profile at dir or, if dir is empty, the first default
// location that holds a Session database.
func Locate(dir string) (Profile, error) {
	if dir != "" {
		p := Profile{Dir: dir}
		if err := p.check(); err != nil {
			return Profile{}, err
		}
		return p, nil
	}
	candidates := Candidates()
	for _, c := range candidates {
		p := Profile{Dir: c}
		if p.check() == nil {
			return p, nil
		}
	}
	if len(candidates) == 0 {
		return Profile{}, errors.New("no default profile location on this system, use --profile")
	}
	return Profile{}, fmt.Errorf("no Session profile found in %s, use --profile", candidates[0])
}

func (p Profile) check() error {
	info, err := os.Stat(p.Dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("profile directory not found: %s", p.Dir)
	}
	if _, err := os.Stat(p.DBPath()); err != nil {
		return fmt.Errorf("no Session database in %s", p.Dir)
	}
	return nil
}

// ReadConfig reads config.json.
func (p Profile) ReadConfig() (Config, error) {
	var cfg Config
	data, err := os.ReadFile(p.ConfigPath())
	if err != nil {
		return cfg, fmt.Errorf("cannot read config.json in %s", p.Dir)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, errors.New("config.json is not valid JSON")
	}
	return cfg, nil
}

var nonHex = regexp.MustCompile(`[^0-9A-Fa-f]`)

// PasswordKey turns a Session password into a database key. Session hands a
// password that contains anything but hexadecimal digits to SQLCipher as a
// passphrase, and any other password as a blob literal.
func PasswordKey(password string) sqlcipher.Key {
	if nonHex.MatchString(password) {
		return sqlcipher.Passphrase(password)
	}
	return sqlcipher.BlobLiteral(password)
}

// DatabaseKey returns the key of the database. When the profile has no
// password, the key is the one stored in config.json. When it has one, the
// stored key does not open the database and ask is called to obtain the
// password, which is never written anywhere.
func (p Profile) DatabaseKey(ask func() (string, error)) (sqlcipher.Key, error) {
	cfg, err := p.ReadConfig()
	if err != nil {
		return sqlcipher.Key{}, err
	}
	if cfg.DBHasPassword {
		if ask == nil {
			return sqlcipher.Key{}, ErrPasswordRequired
		}
		password, err := ask()
		if err != nil {
			return sqlcipher.Key{}, err
		}
		if password == "" {
			return sqlcipher.Key{}, errors.New("empty password")
		}
		return PasswordKey(password), nil
	}
	if cfg.Key == "" {
		return sqlcipher.Key{}, errors.New("config.json holds no database key")
	}
	return PasswordKey(cfg.Key), nil
}

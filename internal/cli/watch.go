// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Chocapikk/session-export/internal/export"
	"github.com/Chocapikk/session-export/internal/profile"
)

// within reports whether path is dir or lies inside it.
func within(dir, path string) bool {
	d, err1 := filepath.Abs(dir)
	p, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	if r, err := filepath.EvalSymlinks(d); err == nil {
		d = r
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// dbState is the modification time and size of the database and of its
// write-ahead log.
type dbState [2]struct {
	mtime time.Time
	size  int64
}

func readState(prof profile.Profile) dbState {
	var s dbState
	for i, path := range []string{prof.DBPath(), prof.WALPath()} {
		if info, err := os.Stat(path); err == nil {
			s[i].mtime, s[i].size = info.ModTime(), info.Size()
		}
	}
	return s
}

// watch runs an export, then another one each time the database files
// changed, checking every interval. It stays in the foreground until it is
// interrupted.
func (a *app) watch(ef exportFlags, opt export.Options) error {
	prof, err := profile.Locate(a.profileDir)
	if err != nil {
		return fail(nil, "%v", err)
	}
	interval := time.Duration(ef.interval) * time.Second
	fmt.Fprintf(a.stdout, "Watching the Session database every %d seconds. Press Ctrl+C to stop.\n", ef.interval)

	var last dbState
	first := true
	for {
		state := readState(prof)
		if first || state != last {
			fmt.Fprintf(a.stdout, "[%s] ", time.Now().Format("2006-01-02 15:04:05"))
			if err := a.exportOnce(ef, opt); err != nil {
				if first {
					return err // a bad setup should not loop forever
				}
				fmt.Fprintf(a.stdout, "export failed: %v\n", err)
			}
			last, first = state, false
		}
		select {
		case <-a.ctx.Done():
			fmt.Fprintln(a.stdout, "Stopped.")
			return nil
		case <-time.After(interval):
		}
	}
}

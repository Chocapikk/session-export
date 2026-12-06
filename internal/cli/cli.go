// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package cli implements the command line of session-export.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/Chocapikk/session-export/internal/export"
	"github.com/Chocapikk/session-export/internal/profile"
	"github.com/Chocapikk/session-export/internal/sqlcipher"
	"github.com/Chocapikk/session-export/internal/store"
)

const prog = "session-export"

// Version is set at build time by the release process.
var Version = "dev"

const usage = `Usage:
  session-export list   [--all] [options]
  session-export export --all | --conv <id-or-name> [--conv ...] --out DIR [options]
  session-export watch  --all | --conv <id-or-name> [--conv ...] --out DIR [--interval SECONDS] [options]
  session-export version

Run "session-export <command> --help" for the options of a command.
`

// userError is an error whose message is meant to be read by the user as is.
// The wrapped error, if any, is only shown with --debug.
type userError struct {
	msg string
	err error
}

func (e *userError) Error() string { return e.msg }
func (e *userError) Unwrap() error { return e.err }

func fail(err error, format string, args ...any) error {
	return &userError{msg: fmt.Sprintf(format, args...), err: err}
}

type app struct {
	ctx    context.Context
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	// common options
	profileDir    string
	debug         bool
	passwordStdin bool

	password string // asked once per process, kept in memory only
	asked    bool
	warned   bool // the newer schema warning was printed
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// Run executes the command line and returns the process exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{ctx: ctx, stdin: stdin, stdout: stdout, stderr: stderr}
	err := a.run(args)
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	line := strings.ReplaceAll(err.Error(), "\n", " ")
	fmt.Fprintf(stderr, "%s: %s\n", prog, line)
	if a.debug {
		var ue *userError
		if errors.As(err, &ue) && ue.err != nil {
			fmt.Fprintf(stderr, "%s: detail: %v\n", prog, ue.err)
		}
	}
	return 1
}

func (a *app) run(args []string) error {
	if len(args) == 0 {
		return fail(nil, "no command given (commands: list, export, watch; see --help)")
	}
	switch args[0] {
	case "list":
		return a.cmdList(args[1:])
	case "export":
		return a.cmdExport(args[1:], false)
	case "watch":
		return a.cmdExport(args[1:], true)
	case "version", "--version":
		fmt.Fprintf(a.stdout, "%s %s\n", prog, Version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, usage)
		return nil
	default:
		return fail(nil, "unknown command %q (commands: list, export, watch)", args[0])
	}
}

func (a *app) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(prog+" "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors and help are printed by parse
	fs.StringVar(&a.profileDir, "profile", "", "Session profile `directory` (default: the standard location)")
	fs.BoolVar(&a.debug, "debug", false, "show error details")
	fs.BoolVar(&a.passwordStdin, "password-stdin", false, "read the Session password from standard input instead of the terminal")
	return fs
}

func (a *app) parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(a.stdout, "Options of %s:\n", fs.Name())
			fs.SetOutput(a.stdout)
			fs.PrintDefaults()
			return err
		}
		return fail(nil, "%v", err)
	}
	if fs.NArg() > 0 {
		return fail(nil, "unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// askPassword obtains the Session password once and keeps it in memory for
// the life of the process, so that watch mode does not ask again.
func (a *app) askPassword() (string, error) {
	if a.asked {
		return a.password, nil
	}
	var pw string
	if a.passwordStdin {
		line, err := bufio.NewReader(a.stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", fail(err, "no password on standard input")
		}
		pw = strings.TrimRight(line, "\r\n")
	} else {
		f, ok := a.stdin.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			return "", fail(profile.ErrPasswordRequired,
				"this profile is protected by a password: run in a terminal or use --password-stdin")
		}
		fmt.Fprint(a.stderr, "Session password: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(a.stderr)
		if err != nil {
			return "", fail(err, "cannot read the password")
		}
		pw = string(b)
	}
	a.password, a.asked = pw, true
	return pw, nil
}

// open locates the profile and opens a snapshot of its database.
func (a *app) open() (profile.Profile, *store.Store, error) {
	prof, err := profile.Locate(a.profileDir)
	if err != nil {
		return prof, nil, fail(nil, "%v", err)
	}
	key, err := prof.DatabaseKey(a.askPassword)
	if err != nil {
		var ue *userError
		if errors.As(err, &ue) {
			return prof, nil, err
		}
		return prof, nil, fail(nil, "%v", err)
	}
	st, err := store.Open(prof, key)
	if err != nil {
		return prof, nil, a.openError(err)
	}
	if st.SchemaNewer && !a.warned {
		a.warned = true
		fmt.Fprintf(a.stderr, "%s: warning: database schema version %d is newer than the last one checked (%d)\n",
			prog, st.SchemaVersion, store.MaxCheckedSchemaVersion)
	}
	return prof, st, nil
}

func (a *app) openError(err error) error {
	var se *store.SchemaError
	switch {
	case errors.Is(err, sqlcipher.ErrWrongKey):
		if a.asked {
			a.asked, a.password = false, ""
			return fail(err, "wrong password")
		}
		return fail(err, "the key in config.json does not open the database")
	case errors.As(err, &se):
		return fail(err, "%v", err)
	default:
		return fail(err, "cannot open the database: %v", err)
	}
}

func (a *app) cmdList(args []string) error {
	fs := a.flagSet("list")
	all := fs.Bool("all", false, "also list conversations without any message")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	_, st, err := a.open()
	if err != nil {
		return err
	}
	defer st.Close()
	convs, err := st.Conversations()
	if err != nil {
		return fail(err, "cannot read the conversations")
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tTYPE\tMESSAGES\tLAST MESSAGE")
	shown := 0
	for _, c := range convs {
		if c.MessageCount == 0 && !*all {
			continue
		}
		last := "-"
		if !c.LastMessage.IsZero() {
			last = c.LastMessage.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", c.ShortID(), oneLine(c.Label()), c.Type, c.MessageCount, last)
		shown++
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if hidden := len(convs) - shown; hidden > 0 {
		fmt.Fprintf(a.stderr, "%d conversations without messages not shown (use --all)\n", hidden)
	}
	return nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type exportFlags struct {
	all         bool
	convs       multiFlag
	out         string
	formats     string
	attachments bool
	noAttach    bool
	since       string
	archive     bool
	interval    int
}

func parseSince(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q: use YYYY-MM-DD or an RFC 3339 date and time", s)
}

func (a *app) cmdExport(args []string, watch bool) error {
	name := "export"
	if watch {
		name = "watch"
	}
	var ef exportFlags
	fs := a.flagSet(name)
	fs.BoolVar(&ef.all, "all", false, "export every conversation that has messages")
	fs.Var(&ef.convs, "conv", "conversation to export, by `id-or-name` (repeatable)")
	fs.StringVar(&ef.out, "out", "", "output `directory`")
	fs.StringVar(&ef.formats, "format", "text,json", "output `formats`: text, json or both")
	fs.BoolVar(&ef.attachments, "attachments", true, "decrypt and export attachments")
	fs.BoolVar(&ef.noAttach, "no-attachments", false, "do not export attachments")
	fs.StringVar(&ef.since, "since", "", "only messages sent on or after `DATE` (YYYY-MM-DD, local time)")
	fs.BoolVar(&ef.archive, "archive", false, "also keep a timestamped snapshot of each conversation that changed")
	if watch {
		fs.IntVar(&ef.interval, "interval", 120, "`seconds` between two checks of the database")
	}
	if err := a.parse(fs, args); err != nil {
		return err
	}

	if ef.out == "" {
		return fail(nil, "--out is required")
	}
	if ef.all == (len(ef.convs) > 0) {
		return fail(nil, "use either --all or --conv")
	}
	since, err := parseSince(ef.since)
	if err != nil {
		return fail(nil, "%v", err)
	}
	opt := export.Options{
		OutDir:      ef.out,
		Attachments: ef.attachments && !ef.noAttach,
		Since:       since,
		Archive:     ef.archive,
	}
	for _, f := range strings.Split(ef.formats, ",") {
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "text", "txt":
			opt.Text = true
		case "json":
			opt.JSON = true
		case "":
		default:
			return fail(nil, "unknown format %q (formats: text, json)", f)
		}
	}
	if !opt.Text && !opt.JSON {
		return fail(nil, "--format selects nothing")
	}

	if !watch {
		return a.exportOnce(ef, opt)
	}
	if ef.interval < 1 {
		return fail(nil, "--interval must be at least 1 second")
	}
	return a.watch(ef, opt)
}

// exportOnce opens a snapshot, exports and prints a summary.
func (a *app) exportOnce(ef exportFlags, opt export.Options) error {
	prof, st, err := a.open()
	if err != nil {
		return err
	}
	defer st.Close()
	if within(prof.Dir, opt.OutDir) {
		return fail(nil, "the output directory must not be inside the Session profile")
	}
	convs, err := st.Conversations()
	if err != nil {
		return fail(err, "cannot read the conversations")
	}
	var selected []store.Conversation
	if ef.all {
		for _, c := range convs {
			if c.MessageCount > 0 {
				selected = append(selected, c)
			}
		}
	} else {
		selected, err = export.Select(convs, ef.convs)
		if err != nil {
			return fail(nil, "%v", err)
		}
	}
	opt.AttachmentsDir = prof.AttachmentsDir()
	ex, err := export.New(st, opt)
	if err != nil {
		return fail(err, "cannot prepare the export: %v", err)
	}
	results, err := ex.Run(a.ctx, selected)
	a.summary(results)
	if err != nil {
		return fail(err, "%v", err)
	}
	return nil
}

func (a *app) summary(results []export.Result) {
	var wrote, msgs, newAtt, failed, missing int
	for _, r := range results {
		if r.Wrote() {
			wrote++
		}
		msgs += r.Messages
		newAtt += r.NewAttachments
		failed += r.FailedAttachments
		missing += r.MissingAttachments
	}
	if wrote == 0 {
		fmt.Fprintf(a.stdout, "Nothing new: %d conversations, %d messages, nothing written.\n", len(results), msgs)
	} else {
		fmt.Fprintf(a.stdout, "Exported %d of %d conversations (%d messages), %d new attachments.\n",
			wrote, len(results), msgs, newAtt)
	}
	if missing > 0 {
		fmt.Fprintf(a.stdout, "%d attachments are not in the profile (not downloaded, or removed).\n", missing)
	}
	if failed > 0 {
		fmt.Fprintf(a.stdout, "%d attachments could not be decrypted.\n", failed)
	}
}

// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

// Package export writes conversations to JSON and text files, and only
// rewrites what changed since the previous run.
package export

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Chocapikk/session-export/internal/attach"
	"github.com/Chocapikk/session-export/internal/store"
)

const (
	jsonName = "conversation.json"
	textName = "conversation.txt"
	timeFmt  = "2006-01-02T15:04:05.000Z"
)

// Options controls an export run.
type Options struct {
	OutDir         string
	JSON           bool
	Text           bool
	Attachments    bool
	AttachmentsDir string    // encrypted attachments of the profile
	Since          time.Time // zero means everything
	Archive        bool
	Now            func() time.Time // defaults to time.Now
}

// Document is the content of conversation.json.
type Document struct {
	ConvID       string    `json:"conv_id"`
	Label        string    `json:"label"`
	Type         string    `json:"type"`
	ExportedAt   string    `json:"exported_at"`
	MessageCount int       `json:"message_count"`
	Messages     []Message `json:"messages"`
}

// Message is one message of a Document.
type Message struct {
	ID          string       `json:"id"`
	Direction   string       `json:"direction"`
	Author      string       `json:"author"`
	AuthorName  string       `json:"author_name,omitempty"`
	Body        string       `json:"body"`
	SentAt      string       `json:"sent_at,omitempty"`
	ReceivedAt  string       `json:"received_at,omitempty"`
	Deleted     bool         `json:"deleted,omitempty"`
	Event       string       `json:"event,omitempty"`
	EventDetail string       `json:"event_detail,omitempty"`
	Quote       *Quote       `json:"quote,omitempty"`
	Reactions   []Reaction   `json:"reactions,omitempty"`
	Links       []Link       `json:"link_previews,omitempty"`
	Attachments []Attachment `json:"attachments"`
}

// Attachment describes a file attached to a message. File is empty when the
// file was not exported.
type Attachment struct {
	File        string `json:"file,omitempty"`
	Name        string `json:"name,omitempty"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Voice       bool   `json:"voice_message,omitempty"`
}

// Quote is a reply reference.
type Quote struct {
	Author     string `json:"author"`
	AuthorName string `json:"author_name,omitempty"`
	SentAt     string `json:"sent_at,omitempty"`
}

// Reaction is an emoji and how many people used it.
type Reaction struct {
	Emoji string `json:"emoji"`
	Count int    `json:"count"`
}

// Link is a link preview.
type Link struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// Result says what an export did for one conversation.
type Result struct {
	Conversation       store.Conversation
	Dir                string
	Messages           int
	Changed            bool // conversation files were written
	NewAttachments     int
	FailedAttachments  int
	MissingAttachments int // referenced by a message, absent from the profile
}

// Wrote reports whether the run wrote anything for this conversation.
func (r Result) Wrote() bool { return r.Changed || r.NewAttachments > 0 }

// Exporter exports conversations from an open store.
type Exporter struct {
	st     *store.Store
	opt    Options
	names  map[string]string
	attKey []byte
}

// New prepares an export.
func New(st *store.Store, opt Options) (*Exporter, error) {
	if opt.OutDir == "" {
		return nil, errors.New("no output directory")
	}
	if !opt.JSON && !opt.Text {
		return nil, errors.New("no output format selected")
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	names, err := st.ContactNames()
	if err != nil {
		return nil, err
	}
	e := &Exporter{st: st, opt: opt, names: names}
	if opt.Attachments {
		if e.attKey, err = st.AttachmentKey(); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// Run exports the given conversations one after the other.
func (e *Exporter) Run(ctx context.Context, convs []store.Conversation) ([]Result, error) {
	results := make([]Result, 0, len(convs))
	for _, c := range convs {
		if err := ctx.Err(); err != nil {
			return results, errors.New("interrupted")
		}
		r, err := e.exportOne(c)
		if err != nil {
			return results, fmt.Errorf("export %s: %w", c.ShortID(), err)
		}
		results = append(results, r)
	}
	return results, nil
}

func isoTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeFmt)
}

func (e *Exporter) exportOne(c store.Conversation) (Result, error) {
	res := Result{Conversation: c}
	msgs, err := e.st.Messages(c.ID, e.opt.Since)
	if err != nil {
		return res, err
	}
	res.Messages = len(msgs)
	dir, err := conversationDir(e.opt.OutDir, c)
	if err != nil {
		return res, err
	}
	res.Dir = dir

	doc := Document{
		ConvID:       c.ID,
		Label:        c.Label(),
		Type:         c.Type,
		MessageCount: len(msgs),
		Messages:     make([]Message, 0, len(msgs)),
	}
	used := map[string]bool{}
	for _, m := range msgs {
		out := Message{
			ID:          m.ID,
			Direction:   "in",
			Author:      m.Source,
			Body:        m.Body,
			SentAt:      isoTime(m.SentAt),
			ReceivedAt:  isoTime(m.ReceivedAt),
			Deleted:     m.Deleted,
			Event:       m.Event,
			EventDetail: m.EventDetail,
			Attachments: []Attachment{},
		}
		if m.Outgoing {
			out.Direction = "out"
			if out.Author == "" {
				out.Author = e.st.OurID
			}
		}
		if out.Author != e.st.OurID {
			out.AuthorName = e.names[out.Author]
		}
		if m.Quote != nil {
			out.Quote = &Quote{Author: m.Quote.Author, SentAt: isoTime(m.Quote.SentAt)}
			if m.Quote.Author != e.st.OurID {
				out.Quote.AuthorName = e.names[m.Quote.Author]
			}
		}
		for _, r := range m.Reactions {
			out.Reactions = append(out.Reactions, Reaction{Emoji: r.Emoji, Count: r.Count})
		}
		for _, p := range m.Previews {
			out.Links = append(out.Links, Link{URL: p.URL, Title: p.Title})
		}
		for i, a := range m.Attachments {
			att := Attachment{Name: a.FileName, ContentType: a.ContentType, Size: a.Size, Voice: a.Voice}
			if e.opt.Attachments {
				name := attachmentFileName(m.SentAt, a, i, used)
				switch e.exportAttachment(dir, name, a) {
				case attWritten:
					res.NewAttachments++
					att.File = "attachments/" + name
				case attPresent:
					att.File = "attachments/" + name
				case attMissing:
					res.MissingAttachments++
				case attFailed:
					res.FailedAttachments++
				}
			}
			out.Attachments = append(out.Attachments, att)
		}
		doc.Messages = append(doc.Messages, out)
	}

	changed, err := e.writeDocument(dir, &doc)
	res.Changed = changed
	return res, err
}

type attStatus int

const (
	attWritten attStatus = iota
	attPresent
	attMissing
	attFailed
)

// exportAttachment decrypts one attachment into dir/attachments unless it is
// already there.
func (e *Exporter) exportAttachment(dir, name string, a store.Attachment) attStatus {
	dest := filepath.Join(dir, "attachments", name)
	if _, err := os.Stat(dest); err == nil {
		return attPresent
	}
	if a.Path == "" || e.attKey == nil {
		return attMissing
	}
	rel := filepath.FromSlash(a.Path)
	if !filepath.IsLocal(rel) {
		return attFailed
	}
	src := filepath.Join(e.opt.AttachmentsDir, rel)
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return attMissing
	}
	// Two streaming passes, each with constant memory. The first one only
	// authenticates, so a damaged file or a wrong key writes nothing at all.
	// The second one decrypts to a temporary file that takes its final name
	// once it is complete and authenticated again.
	if err := attach.DecryptFile(e.attKey, src, io.Discard); err != nil {
		return attFailed
	}
	err := writeAtomic(dest, func(w io.Writer) error {
		return attach.DecryptFile(e.attKey, src, w)
	})
	if err != nil {
		return attFailed
	}
	return attWritten
}

// writeDocument writes the conversation files if their content differs from
// what is on disk, and reports whether it wrote anything.
func (e *Exporter) writeDocument(dir string, doc *Document) (bool, error) {
	now := e.opt.Now().UTC()
	changed := false

	var jsonBytes []byte
	if e.opt.JSON || e.opt.Archive {
		// The export time is not content: reuse the previous one to compare.
		jsonPath := filepath.Join(dir, jsonName)
		old, _ := os.ReadFile(jsonPath)
		var prev struct {
			ExportedAt string `json:"exported_at"`
		}
		if json.Unmarshal(old, &prev) == nil && prev.ExportedAt != "" {
			doc.ExportedAt = prev.ExportedAt
			b, err := marshal(doc)
			if err != nil {
				return false, err
			}
			if bytes.Equal(b, old) {
				jsonBytes = b
			}
		}
		if jsonBytes == nil {
			doc.ExportedAt = now.Format(timeFmt)
			b, err := marshal(doc)
			if err != nil {
				return false, err
			}
			jsonBytes = b
			if e.opt.JSON {
				if err := writeFileAtomic(jsonPath, b); err != nil {
					return false, err
				}
				changed = true
			}
		}
	}

	if e.opt.Text {
		textPath := filepath.Join(dir, textName)
		text := renderText(doc, e.st.OurID)
		if old, err := os.ReadFile(textPath); err != nil || !bytes.Equal(old, text) {
			if err := writeFileAtomic(textPath, text); err != nil {
				return false, err
			}
			changed = true
		}
	}

	if e.opt.Archive && changed {
		name := now.Format("20060102-150405") + ".json"
		if err := writeFileAtomic(filepath.Join(dir, "archive", name), jsonBytes); err != nil {
			return false, err
		}
	}
	return changed, nil
}

func marshal(doc *Document) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeFileAtomic writes data to path. See writeAtomic.
func writeFileAtomic(path string, data []byte) error {
	return writeAtomic(path, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// writeAtomic creates path with mode 0600 from what fill writes, creating
// missing directories with mode 0700. The content goes to a temporary file
// that is renamed at the end: the file appears complete or not at all, and
// nothing is left if fill fails.
func writeAtomic(path string, fill func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	buf := bufio.NewWriterSize(tmp, 256*1024)
	err = fill(buf)
	if err == nil {
		err = buf.Flush()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// conversationDir returns the directory of a conversation inside out. A
// directory made by an earlier run is reused even if the label changed since.
func conversationDir(out string, c store.Conversation) (string, error) {
	suffix := "-" + c.ShortID()
	entries, err := os.ReadDir(out)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, en := range entries {
		if !en.IsDir() || !strings.HasSuffix(en.Name(), suffix) {
			continue
		}
		dir := filepath.Join(out, en.Name())
		data, err := os.ReadFile(filepath.Join(dir, jsonName))
		var prev struct {
			ConvID string `json:"conv_id"`
		}
		if err != nil || json.Unmarshal(data, &prev) != nil || prev.ConvID == c.ID {
			return dir, nil
		}
	}
	return filepath.Join(out, sanitize(c.Label(), 60)+suffix), nil
}

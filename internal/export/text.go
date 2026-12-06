// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package export

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Chocapikk/session-export/internal/store"
)

// extensions gives a file extension to attachments that have no file name.
var extensions = map[string]string{
	"application/pdf":  ".pdf",
	"application/zip":  ".zip",
	"audio/aac":        ".aac",
	"audio/mp4":        ".m4a",
	"audio/mpeg":       ".mp3",
	"audio/ogg":        ".ogg",
	"audio/wav":        ".wav",
	"audio/webm":       ".weba",
	"image/gif":        ".gif",
	"image/heic":       ".heic",
	"image/jpeg":       ".jpg",
	"image/jpg":        ".jpg",
	"image/png":        ".png",
	"image/svg+xml":    ".svg",
	"image/webp":       ".webp",
	"text/plain":       ".txt",
	"video/mp4":        ".mp4",
	"video/quicktime":  ".mov",
	"video/webm":       ".webm",
	"video/x-matroska": ".mkv",
}

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// sanitize turns any string into a safe file name component of at most max
// characters. Letters and digits of any script are kept.
func sanitize(s string, max int) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		ok := unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '.'
		if !ok {
			r = '_'
		}
		if r == '_' && lastUnderscore {
			continue
		}
		lastUnderscore = r == '_'
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), "_. ")
	if utf8.RuneCountInString(out) > max {
		out = strings.TrimRight(string([]rune(out)[:max]), "_. ")
	}
	if out == "" {
		return "unnamed"
	}
	stem, _, _ := strings.Cut(out, ".")
	if reservedNames[strings.ToUpper(stem)] {
		out = "_" + out
	}
	return out
}

// sanitizeFileName is sanitize for a file name: the extension survives the
// length limit.
func sanitizeFileName(name string, max int) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	ext := path.Ext(name)
	if len(ext) > 12 || len(ext) == len(name) {
		ext = ""
	}
	stem := sanitize(strings.TrimSuffix(name, ext), max-len(ext))
	if ext == "" {
		return stem
	}
	return stem + "." + sanitize(ext[1:], 11)
}

func extensionFor(contentType string) string {
	ct, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(contentType)), ";")
	ct = strings.TrimSpace(ct)
	if ext, ok := extensions[ct]; ok {
		return ext
	}
	if _, sub, ok := strings.Cut(ct, "/"); ok && sub != "" && sub != "octet-stream" {
		return "." + sanitize(sub, 10)
	}
	return ".bin"
}

// attachmentFileName builds "<sent_at in ms>_<file name>" and makes it unique
// within the conversation. An attachment without a file name gets one from
// its content type.
func attachmentFileName(sentAt time.Time, a store.Attachment, index int, used map[string]bool) string {
	name := ""
	if strings.TrimSpace(a.FileName) != "" {
		name = sanitizeFileName(a.FileName, 100)
	} else {
		stem := "attachment"
		if a.Voice {
			stem = "voice-message"
		}
		name = fmt.Sprintf("%s-%d%s", stem, index+1, extensionFor(a.ContentType))
	}
	var ms int64
	if !sentAt.IsZero() {
		ms = sentAt.UnixMilli()
	}
	full := fmt.Sprintf("%d_%s", ms, name)
	ext := path.Ext(full)
	for n := 2; used[strings.ToLower(full)]; n++ {
		full = fmt.Sprintf("%d_%s-%d%s", ms, strings.TrimSuffix(name, ext), n, ext)
	}
	used[strings.ToLower(full)] = true
	return full
}

func textTime(iso string) string {
	t, err := time.Parse(timeFmt, iso)
	if err != nil {
		return "unknown time"
	}
	return t.Format("2006-01-02 15:04:05 UTC")
}

func displayName(id, name, ourID string) string {
	switch {
	case id != "" && id == ourID:
		return "Me"
	case name != "":
		return name
	case id != "":
		return store.ShortID(id)
	default:
		return "unknown"
	}
}

// renderText builds conversation.txt. It depends only on the content of the
// document, never on the time of the export, so that an unchanged
// conversation renders to the same bytes.
func renderText(doc *Document, ourID string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Conversation: %s\n", doc.Label)
	fmt.Fprintf(&b, "Type: %s\n", doc.Type)
	fmt.Fprintf(&b, "Id: %s\n", doc.ConvID)
	fmt.Fprintf(&b, "Messages: %d\n", doc.MessageCount)
	for _, m := range doc.Messages {
		when := m.SentAt
		if when == "" {
			when = m.ReceivedAt
		}
		who := displayName(m.Author, m.AuthorName, ourID)
		if m.Direction == "out" {
			who = "Me"
		}
		fmt.Fprintf(&b, "\n[%s] %s:\n", textTime(when), who)
		if m.Quote != nil {
			fmt.Fprintf(&b, "  [reply to %s, message of %s]\n",
				displayName(m.Quote.Author, m.Quote.AuthorName, ourID), textTime(m.Quote.SentAt))
		}
		if m.Event != "" {
			if m.EventDetail != "" {
				fmt.Fprintf(&b, "  [%s: %s]\n", m.Event, m.EventDetail)
			} else {
				fmt.Fprintf(&b, "  [%s]\n", m.Event)
			}
		}
		if m.Deleted {
			b.WriteString("  [deleted]\n")
		}
		if m.Body != "" {
			for _, line := range strings.Split(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n") {
				fmt.Fprintf(&b, "  %s\n", line)
			}
		}
		for _, l := range m.Links {
			if l.Title != "" {
				fmt.Fprintf(&b, "  [link: %s <%s>]\n", l.Title, l.URL)
			} else {
				fmt.Fprintf(&b, "  [link: %s]\n", l.URL)
			}
		}
		for _, a := range m.Attachments {
			kind := "attachment"
			if a.Voice {
				kind = "voice message"
			}
			where := a.File
			if where == "" {
				where = a.Name
				if where == "" {
					where = "no name"
				}
				where += ", not exported"
			}
			fmt.Fprintf(&b, "  [%s: %s (%s, %d bytes)]\n", kind, where, a.ContentType, a.Size)
		}
		if len(m.Reactions) > 0 {
			parts := make([]string, len(m.Reactions))
			for i, r := range m.Reactions {
				parts[i] = fmt.Sprintf("%s x%d", r.Emoji, r.Count)
			}
			fmt.Fprintf(&b, "  [reactions: %s]\n", strings.Join(parts, ", "))
		}
	}
	return b.Bytes()
}

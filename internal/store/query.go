// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Conversation types as they appear in the export.
const (
	TypePrivate    = "private"
	TypeGroup      = "group"
	TypeCommunity  = "community"
	TypeNoteToSelf = "note_to_self"
)

// Conversation is one row of the conversations table with message counters.
type Conversation struct {
	ID           string
	Type         string
	Name         string // nickname, else profile name, may be empty
	MessageCount int
	LastMessage  time.Time // zero when there is no message
}

var hexID = regexp.MustCompile(`^[0-9a-f]{66}$`)

// ShortID is a short stable identifier for a conversation: the start of the
// account or group id, or a hash for ids that are URLs.
func ShortID(id string) string {
	if hexID.MatchString(id) {
		return id[:10]
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:10]
}

// ShortID returns the short identifier of the conversation.
func (c Conversation) ShortID() string { return ShortID(c.ID) }

// Label is the name to show for the conversation.
func (c Conversation) Label() string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Type == TypeNoteToSelf:
		return "Note to Self"
	default:
		return c.ShortID()
	}
}

// conversationType maps a row to an export type. Communities are recognised
// by their id, which is the URL of the room since schema 30 and started with
// "publicChat:" before; groups by the type column; and "Note to Self" is the
// private conversation with our own account id.
func conversationType(id, dbType, ourID string) string {
	switch {
	case strings.HasPrefix(id, "http"), strings.HasPrefix(id, "publicChat:"):
		return TypeCommunity
	case dbType == "group" || dbType == "groupv2":
		return TypeGroup
	case ourID != "" && id == ourID:
		return TypeNoteToSelf
	default:
		return TypePrivate
	}
}

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// Conversations returns every conversation, most recently active first.
func (s *Store) Conversations() ([]Conversation, error) {
	rows, err := s.db.Query(`
		SELECT c.id, COALESCE(c.type, ''), COALESCE(c.nickname, ''),
		       COALESCE(c.displayNameInProfile, ''),
		       COUNT(m.id), COALESCE(MAX(COALESCE(m.sent_at, m.received_at)), 0)
		FROM conversations c
		LEFT JOIN messages m ON m.conversationId = c.id
		GROUP BY c.id
		ORDER BY 6 DESC, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		var c Conversation
		var dbType, nickname, name string
		var last int64
		if err := rows.Scan(&c.ID, &dbType, &nickname, &name, &c.MessageCount, &last); err != nil {
			return nil, err
		}
		c.Type = conversationType(c.ID, dbType, s.OurID)
		c.Name = strings.TrimSpace(nickname)
		if c.Name == "" {
			c.Name = strings.TrimSpace(name)
		}
		c.LastMessage = millis(last)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Attachment is a file attached to a message.
type Attachment struct {
	Path        string // relative to the attachments directory, may be empty
	FileName    string
	ContentType string
	Size        int64
	Voice       bool
}

// Quote is a reply reference. Session stores the author and the timestamp of
// the quoted message, not its text.
type Quote struct {
	Author string
	SentAt time.Time
}

// Reaction is one emoji with the number of people who used it.
type Reaction struct {
	Emoji string
	Count int
}

// LinkPreview is a link preview attached to a message.
type LinkPreview struct {
	URL   string
	Title string
}

// Message is one row of the messages table, with the useful parts of its
// JSON column decoded.
type Message struct {
	ID          string
	Outgoing    bool
	Source      string // account id of the author
	Body        string
	SentAt      time.Time
	ReceivedAt  time.Time
	Deleted     bool // the database marks it as deleted
	Attachments []Attachment
	Quote       *Quote
	Reactions   []Reaction
	Previews    []LinkPreview
	// Event is set for rows that are not ordinary messages: "call",
	// "group_update", "disappearing_messages", "data_extraction",
	// "message_request_response", "community_invitation", "interaction",
	// "unsupported". EventDetail gives more when the database has it.
	Event       string
	EventDetail string
}

// Messages returns the messages of a conversation in chronological order.
// A non-zero since keeps only messages sent at or after it.
func (s *Store) Messages(convID string, since time.Time) ([]Message, error) {
	var sinceMs int64
	if !since.IsZero() {
		sinceMs = since.UnixMilli()
	}
	rows, err := s.db.Query(`
		SELECT id, COALESCE(type, ''), COALESCE(source, ''), COALESCE(body, ''),
		       COALESCE(sent_at, 0), COALESCE(received_at, 0),
		       COALESCE(isDeleted, 0), COALESCE(json, '')
		FROM messages
		WHERE conversationId = ? AND COALESCE(sent_at, received_at, 0) >= ?
		ORDER BY COALESCE(sent_at, received_at, 0), COALESCE(received_at, 0), id`,
		convID, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var kind, raw string
		var sent, received int64
		var deleted sql.NullInt64
		if err := rows.Scan(&m.ID, &kind, &m.Source, &m.Body, &sent, &received, &deleted, &raw); err != nil {
			return nil, err
		}
		m.Outgoing = kind == "outgoing"
		m.SentAt = millis(sent)
		m.ReceivedAt = millis(received)
		m.Deleted = deleted.Int64 != 0
		decodeMessageJSON(&m, raw)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ContactNames maps account ids to the names known for them.
func (s *Store) ContactNames() (map[string]string, error) {
	rows, err := s.db.Query(`
		SELECT id, COALESCE(NULLIF(TRIM(nickname), ''), TRIM(displayNameInProfile), '')
		FROM conversations WHERE type = 'private'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if name != "" {
			out[id] = name
		}
	}
	return out, rows.Err()
}

// flexInt decodes a JSON number that may also be written as a string.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	if x, err := strconv.ParseFloat(s, 64); err == nil {
		*f = flexInt(x)
	}
	return nil
}

const voiceMessageFlag = 1

// decodeMessageJSON fills the fields of m that live in the JSON column. Each
// field is decoded on its own, so one unexpected value never hides the rest.
func decodeMessageJSON(m *Message, raw string) {
	var fields map[string]json.RawMessage
	if raw == "" || json.Unmarshal([]byte(raw), &fields) != nil {
		return
	}
	present := func(name string) bool {
		v, ok := fields[name]
		if !ok {
			return false
		}
		s := strings.TrimSpace(string(v))
		return s != "null" && s != "false" && s != `""` && s != "0"
	}

	var atts []struct {
		Path        string  `json:"path"`
		FileName    string  `json:"fileName"`
		ContentType string  `json:"contentType"`
		Size        flexInt `json:"size"`
		Flags       flexInt `json:"flags"`
		IsVoice     bool    `json:"isVoiceMessage"`
	}
	if json.Unmarshal(fields["attachments"], &atts) == nil {
		for _, a := range atts {
			m.Attachments = append(m.Attachments, Attachment{
				Path:        a.Path,
				FileName:    a.FileName,
				ContentType: a.ContentType,
				Size:        int64(a.Size),
				Voice:       a.IsVoice || int64(a.Flags)&voiceMessageFlag != 0,
			})
		}
	}

	var quote struct {
		Author    string  `json:"author"`
		Timestamp flexInt `json:"timestamp"`
		ID        flexInt `json:"id"`
	}
	if present("quote") && json.Unmarshal(fields["quote"], &quote) == nil {
		ts := int64(quote.Timestamp)
		if ts == 0 {
			ts = int64(quote.ID)
		}
		if quote.Author != "" || ts != 0 {
			m.Quote = &Quote{Author: quote.Author, SentAt: millis(ts)}
		}
	}

	var reacts map[string]struct {
		Count flexInt `json:"count"`
		Index flexInt `json:"index"`
	}
	if json.Unmarshal(fields["reacts"], &reacts) == nil {
		type indexed struct {
			Reaction
			index int64
		}
		var list []indexed
		for emoji, r := range reacts {
			if r.Count > 0 {
				list = append(list, indexed{Reaction{emoji, int(r.Count)}, int64(r.Index)})
			}
		}
		// Deterministic order: display index, then emoji.
		sort.Slice(list, func(i, j int) bool {
			if list[i].index != list[j].index {
				return list[i].index < list[j].index
			}
			return list[i].Emoji < list[j].Emoji
		})
		for _, r := range list {
			m.Reactions = append(m.Reactions, r.Reaction)
		}
	}

	var previews []struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if json.Unmarshal(fields["preview"], &previews) == nil {
		for _, p := range previews {
			if p.URL != "" {
				m.Previews = append(m.Previews, LinkPreview{URL: p.URL, Title: p.Title})
			}
		}
	}

	var s string
	switch {
	case present("callNotificationType"):
		m.Event = "call"
		if json.Unmarshal(fields["callNotificationType"], &s) == nil {
			m.EventDetail = s
		}
	case present("group_update"):
		m.Event = "group_update"
	case present("expirationTimerUpdate"):
		m.Event = "disappearing_messages"
	case present("dataExtractionNotification"):
		m.Event = "data_extraction"
	case present("messageRequestResponse"):
		m.Event = "message_request_response"
	case present("groupInvitation"):
		m.Event = "community_invitation"
		var inv struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if json.Unmarshal(fields["groupInvitation"], &inv) == nil {
			m.EventDetail = strings.TrimSpace(inv.Name + " " + inv.URL)
		}
	case present("interactionNotification"):
		m.Event = "interaction"
	case present("unsupportedMessage"):
		m.Event = "unsupported"
	}
}

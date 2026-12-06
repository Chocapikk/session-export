// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package export

import (
	"fmt"
	"strings"

	"github.com/Chocapikk/session-export/internal/store"
)

// AmbiguousError is returned when a selector matches several conversations.
type AmbiguousError struct {
	Query      string
	Candidates []store.Conversation
}

func (e *AmbiguousError) Error() string {
	parts := make([]string, len(e.Candidates))
	for i, c := range e.Candidates {
		parts[i] = fmt.Sprintf("%s (%s)", c.ShortID(), c.Label())
	}
	return fmt.Sprintf("%q matches several conversations: %s", e.Query, strings.Join(parts, ", "))
}

// Select resolves each query to exactly one conversation. A query is tried,
// in this order, as an id prefix (full id or short id), as an exact name and
// as a part of a name, ignoring case. The first of these that matches
// anything decides: one match is the answer, several are an error.
func Select(convs []store.Conversation, queries []string) ([]store.Conversation, error) {
	var out []store.Conversation
	seen := map[string]bool{}
	for _, q := range queries {
		c, err := selectOne(convs, q)
		if err != nil {
			return nil, err
		}
		if !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c)
		}
	}
	return out, nil
}

func selectOne(convs []store.Conversation, query string) (store.Conversation, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return store.Conversation{}, fmt.Errorf("empty conversation selector")
	}
	matchers := []func(store.Conversation) bool{
		func(c store.Conversation) bool {
			return strings.HasPrefix(strings.ToLower(c.ID), q) || strings.HasPrefix(c.ShortID(), q)
		},
		func(c store.Conversation) bool { return strings.ToLower(c.Label()) == q },
		func(c store.Conversation) bool { return strings.Contains(strings.ToLower(c.Label()), q) },
	}
	for _, match := range matchers {
		var found []store.Conversation
		for _, c := range convs {
			if match(c) {
				found = append(found, c)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		default:
			return store.Conversation{}, &AmbiguousError{Query: query, Candidates: found}
		}
	}
	return store.Conversation{}, fmt.Errorf("no conversation matches %q", query)
}

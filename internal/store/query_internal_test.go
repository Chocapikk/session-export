// Copyright (c) 2026 Chocapikk
//
// This Source Code Form is subject to the terms of the MVT License,
// v. 1.1. If a copy of the MVT License was not distributed with this
// file, You can obtain one at https://license.mvt.re/1.1/.

package store

import "testing"

func TestConversationType(t *testing.T) {
	const me = "05aa"
	for _, tc := range []struct{ id, dbType, want string }{
		{"05bb", "private", TypePrivate},
		{"15cc", "private", TypePrivate},
		{me, "private", TypeNoteToSelf},
		{"03dd", "groupv2", TypeGroup},
		{"05ee", "group", TypeGroup},
		{"https://community.example/room", "group", TypeCommunity},
		{"http://community.example/room", "group", TypeCommunity},
		{"publicChat:room@community.example", "group", TypeCommunity}, // before schema 30
	} {
		if got := conversationType(tc.id, tc.dbType, me); got != tc.want {
			t.Errorf("%s (%s): got %s, want %s", tc.id, tc.dbType, got, tc.want)
		}
	}
}

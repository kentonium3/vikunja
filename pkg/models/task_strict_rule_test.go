// Vikunja is a to-do list application to facilitate your life.
// Copyright 2018-present Vikunja and contributors. All rights reserved.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStrictRule owns the v2 strict-on-write decision (harness#148 part 2): which writes are
// checked (new or changed rules on a v2-marked task) and which are not (echoes, clears, and
// unmarked v1/CalDAV/import writes).
func TestStrictRule(t *testing.T) {
	str := func(s string) *string { return &s }
	const weeklyMonthDay = "Invalid RRULE: BYMONTHDAY=1 cannot be used with FREQ=WEEKLY; choose another frequency, or use BYDAY to pick weekdays (RFC 5545 section 3.3.10)"
	const easter = "Invalid RRULE: BYEASTER is not part of RFC 5545; remove it"

	tests := []struct {
		name    string
		stored  string // "" means a create
		v2      bool
		repeat  *TaskRepeat
		text    *string
		wantErr string // "" means accepted
		keep    bool
		want    string
	}{
		// Risk: the #148 hole, a structured weekly rule with month days saved through v2.
		{name: "structured weekly+month day refused on v2 create", v2: true,
			repeat: &TaskRepeat{Freq: "weekly", Interval: 1, ByMonthDay: []int{1}}, wantErr: weeklyMonthDay},
		// Risk: the same hole on update of a conforming task.
		{name: "structured weekly+month day refused on v2 update", stored: "FREQ=DAILY", v2: true,
			repeat: &TaskRepeat{Freq: "weekly", Interval: 1, ByMonthDay: []int{1}}, wantErr: weeklyMonthDay},
		// Risk: BYEASTER accepted as new rule text.
		{name: "BYEASTER text refused on v2 update", stored: "FREQ=DAILY", v2: true,
			text: str("FREQ=YEARLY;BYEASTER=1"), wantErr: easter},
		// Risk: the text field's existing wording changes (FR-003 keeps it per field).
		{name: "text weekly+month day keeps today's wording", v2: true,
			text: str("FREQ=WEEKLY;BYMONTHDAY=1"), wantErr: "Invalid RRULE: BYMONTHDAY is not allowed with FREQ=WEEKLY"},
		// Risk: strictness leaks to v1 (FR-007).
		{name: "unmarked (v1) structured weekly+month day accepted",
			repeat: &TaskRepeat{Freq: "weekly", Interval: 1, ByMonthDay: []int{1}}, want: "FREQ=WEEKLY;INTERVAL=1;BYMONTHDAY=1"},
		// Risk: a legacy task becomes uneditable because its echoed rule is re-checked (FR-004).
		{name: "structured echo of a stored non-conforming rule kept", stored: "FREQ=WEEKLY;BYMONTHDAY=1", v2: true,
			repeat: &TaskRepeat{Freq: "weekly", Interval: 1, ByMonthDay: []int{1}}, keep: true, want: "FREQ=WEEKLY;BYMONTHDAY=1"},
		// Risk: BYEASTER refusal placed before echo detection (stale COUNT echo of a BYEASTER rule).
		// The client also echoes the read-back structured repeat, as the web app does.
		{name: "stale-COUNT text echo of a BYEASTER rule kept", stored: "FREQ=YEARLY;BYEASTER=1;COUNT=2", v2: true,
			repeat: taskRepeatFromRRule("FREQ=YEARLY;BYEASTER=1;COUNT=2"),
			text:   str("FREQ=YEARLY;BYEASTER=1;COUNT=3"), keep: true, want: "FREQ=YEARLY;BYEASTER=1;COUNT=2"},
		// Risk: a legacy rule cannot be removed (FR-005).
		{name: "clear of a stored non-conforming rule accepted", stored: "FREQ=YEARLY;BYEASTER=1", v2: true,
			text: str("")},
		// Risk: the strict parser refuses forms RFC 5545 allows.
		{name: "weekly by day", v2: true, text: str("FREQ=WEEKLY;BYDAY=MO,WE"), want: "FREQ=WEEKLY;BYDAY=MO,WE"},
		{name: "monthly numbered by day", v2: true, text: str("FREQ=MONTHLY;BYDAY=2TU"), want: "FREQ=MONTHLY;BYDAY=+2TU"},
		{name: "daily until", v2: true, text: str("FREQ=DAILY;UNTIL=20301231T235959Z"), want: "FREQ=DAILY;UNTIL=20301231T235959Z"},
		{name: "structured monthly last weekday", v2: true,
			repeat: &TaskRepeat{Freq: "monthly", Interval: 1, ByDay: []string{"mo", "tu", "we", "th", "fr"}, BySetPos: []int{-1}},
			want:   "FREQ=MONTHLY;INTERVAL=1;BYSETPOS=-1;BYDAY=MO,TU,WE,TH,FR"},
		{name: "structured yearly month and day", v2: true,
			repeat: &TaskRepeat{Freq: "yearly", Interval: 1, ByMonth: []int{3}, ByMonthDay: []int{15}},
			want:   "FREQ=YEARLY;INTERVAL=1;BYMONTH=3;BYMONTHDAY=15"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			task := &Task{Repeat: tc.repeat, RepeatsText: tc.text}
			if tc.v2 {
				task.MarkV2Rule()
			}
			var d repeatDecision
			var err error
			if tc.stored == "" {
				d, err = resolveCreateRepeat(task)
			} else {
				d, err = resolveUpdateRepeat(tc.stored, task)
			}
			if tc.wantErr != "" {
				var invalid ErrInvalidData
				require.ErrorAs(t, err, &invalid)
				assert.Equal(t, tc.wantErr, invalid.Message)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.keep, d.Keep)
			assert.Equal(t, tc.want, d.Repeats)
		})
	}
}

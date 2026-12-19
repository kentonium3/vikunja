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
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
)

// TestTaskCompletionPreservesDTStart guards a COUNT completion that wrote the rule back without
// its DTSTART: the stored anchor and the task's read-only status were silently lost on the first
// completion. It drives the public Task.Update then reads the task back, for both stored spellings.
func TestTaskCompletionPreservesDTStart(t *testing.T) {
	for name, rule := range map[string]string{
		"two-line DTSTART": "DTSTART:20261201T090000Z\nRRULE:FREQ=DAILY;COUNT=3",
		"inline DTSTART":   "FREQ=DAILY;COUNT=3;DTSTART=20261201T090000Z",
	} {
		t.Run(name, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			s := db.NewSession()
			defer s.Close()
			u := &user.User{ID: 1}

			due := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			_, err := s.ID(1).Cols("repeats", "due_date", "done").Update(&Task{Repeats: rule, DueDate: due})
			require.NoError(t, err)
			withFixedNow(t, time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))

			task := &Task{ID: 1, Title: "task #1", Done: true, DueDate: due, Repeats: rule}
			require.NoError(t, task.Update(s, u))

			read := &Task{ID: 1}
			_, _, err = read.CanRead(s, u)
			require.NoError(t, err)
			assert.False(t, read.Done, "reopened for the next occurrence")
			assert.Contains(t, read.Repeats, "COUNT=2")
			assert.Contains(t, read.Repeats, "DTSTART:20261201T090000Z", "the stored anchor survives the decrement")
			projection := taskRepeatFromRRule(read.Repeats)
			require.NotNil(t, projection)
			assert.True(t, projection.ReadOnly, "a rule holding a DTSTART stays read-only")
		})
	}
}

// TestTaskCompletionCalDAVIntent exercises the ownership seam WP03's CalDAV PUT drives, through the
// public Task.Update: the risks are an explicit clear that still advances the task, and a stale
// client's echo (stripped DTSTART, higher COUNT) replacing the locked rule and resurrecting a
// consumed occurrence.
func TestTaskCompletionCalDAVIntent(t *testing.T) {
	const stored = "DTSTART:20261201T090000Z\nRRULE:FREQ=DAILY;COUNT=2"
	due := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	update := func(t *testing.T, done bool, intent CalDAVRuleIntent) *Task {
		t.Helper()
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()
		_, err := s.ID(1).Cols("repeats", "due_date", "done").Update(&Task{Repeats: stored, DueDate: due})
		require.NoError(t, err)
		withFixedNow(t, time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))

		task := &Task{ID: 1, Title: "changed by CalDAV", Done: done, DueDate: due}
		task.SetCalDAVRuleIntent(intent)
		require.NoError(t, task.Update(s, &user.User{ID: 1}))
		read := &Task{ID: 1}
		_, _, err = read.CanRead(s, &user.User{ID: 1})
		require.NoError(t, err)
		return read
	}

	t.Run("a stale higher-COUNT echo keeps the locked raw rule", func(t *testing.T) {
		read := update(t, false, ClassifyCalDAVRRule(true, "FREQ=DAILY;COUNT=3"))
		assert.Equal(t, "changed by CalDAV", read.Title)
		assert.Equal(t, stored, read.Repeats, "stored DTSTART and COUNT survive an echo that cannot carry them")
	})

	t.Run("a genuine replacement is stored", func(t *testing.T) {
		read := update(t, false, ClassifyCalDAVRRule(true, "FREQ=WEEKLY;COUNT=2"))
		assert.Equal(t, "FREQ=WEEKLY;COUNT=2", read.Repeats)
	})

	// caldav-rrule-omit: an omitted RRULE removes the rule on an ordinary update (FR-001), but a
	// not-done-to-done completion keeps it and advances (FR-006, lead ruling 2026-12-17); an
	// unreadable one keeps it either way (FR-002).
	t.Run("omitted on an update removes the stored rule", func(t *testing.T) {
		read := update(t, false, ClassifyCalDAVRRule(false, ""))
		assert.Empty(t, read.Repeats)
		assert.False(t, read.Done)
		assert.True(t, due.Equal(read.DueDate), "due date unchanged: %v", read.DueDate)
	})

	t.Run("omitted on a completion keeps the stored rule and advances", func(t *testing.T) {
		read := update(t, true, ClassifyCalDAVRRule(false, ""))
		assert.False(t, read.Done, "reopened for the next occurrence")
		assert.Contains(t, read.Repeats, "COUNT=1", "the completion consumed one occurrence of the kept rule")
		assert.Contains(t, read.Repeats, "DTSTART:20261201T090000Z")
		assert.True(t, read.DueDate.After(due), "advanced: %v", read.DueDate)
	})

	t.Run("unreadable keeps the stored rule", func(t *testing.T) {
		assert.Equal(t, stored, update(t, false, ClassifyCalDAVRRule(true, "FREQ=DAILY;COUNT=0")).Repeats)
	})

	t.Run("clear plus complete removes the rule and does not advance", func(t *testing.T) {
		read := update(t, true, ClassifyCalDAVRRule(true, ""))
		assert.Empty(t, read.Repeats)
		assert.True(t, read.Done, "completed without stepping to the next occurrence")
		assert.True(t, due.Equal(read.DueDate), "due date unchanged: %v", read.DueDate)
	})

	t.Run("a value that is not empty but has no rule parts is unreadable, not a clear", func(t *testing.T) {
		assert.Equal(t, CalDAVRuleClear, ClassifyCalDAVRRule(true, "").Kind)
		assert.Equal(t, CalDAVRuleUnreadable, ClassifyCalDAVRRule(true, "   ").Kind)
		assert.Equal(t, CalDAVRuleUnreadable, ClassifyCalDAVRRule(true, "RRULE:").Kind, "RRULE:RRULE: leaves an empty body")
	})

	t.Run("an echo of the owner-zone rendering is judged in the owner's zone, not the writer's", func(t *testing.T) {
		// Risk: judged in the writer's zone the echo reads as a replacement and drops UNTIL.
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()
		const rule = "FREQ=DAILY;COUNT=2;UNTIL=20301103T133000Z"
		nyDue := time.Date(2030, 11, 2, 13, 0, 0, 0, time.UTC)
		// Task 19 is in project 10, owned by user 6; user 1 writes there from UTC.
		_, err := s.ID(6).Cols("timezone").Update(&user.User{Timezone: "America/New_York"})
		require.NoError(t, err)
		_, err = s.ID(1).Cols("timezone").Update(&user.User{Timezone: "UTC"})
		require.NoError(t, err)
		_, err = s.ID(19).Cols("repeats", "due_date").Update(&Task{Repeats: rule, DueDate: nyDue})
		require.NoError(t, err)
		withFixedNow(t, time.Date(2030, 10, 1, 12, 0, 0, 0, time.UTC))

		task := &Task{ID: 19, Title: "task #19", DueDate: nyDue}
		task.SetCalDAVRuleIntent(ClassifyCalDAVRRule(true, "FREQ=DAILY;COUNT=1"))
		require.NoError(t, task.Update(s, &user.User{ID: 1}))
		read := &Task{ID: 19}
		_, _, err = read.CanRead(s, &user.User{ID: 1})
		require.NoError(t, err)
		assert.Equal(t, rule, read.Repeats)
	})

	bucketOf := func(t *testing.T, s *xorm.Session, taskID int64) int64 {
		tb := &TaskBucket{}
		_, err := s.Where("task_id = ? AND project_view_id = 4", taskID).Get(tb)
		require.NoError(t, err)
		return tb.BucketID
	}

	t.Run("a clear that reopens an ended recurring task still leaves the done bucket", func(t *testing.T) {
		// Risk: suppressing bucket routing for every clear strands a reopened task in the done bucket.
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()
		_, err := s.ID(2).Cols("repeats").Update(&Task{Repeats: "FREQ=DAILY;UNTIL=20261201T000000Z"})
		require.NoError(t, err)
		require.EqualValues(t, 3, bucketOf(t, s, 2))

		task := &Task{ID: 2, Title: "task #2 done", Done: false}
		task.SetCalDAVRuleIntent(ClassifyCalDAVRRule(true, ""))
		require.NoError(t, task.Update(s, &user.User{ID: 1}))
		assert.NotEqualValues(t, 3, bucketOf(t, s, 2))
	})

	t.Run("a clear while completing a non-recurring task still moves it to the done bucket", func(t *testing.T) {
		// Risk: the same suppression leaves a completed plain task in its open bucket.
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()
		task := &Task{ID: 1, Title: "task #1", Done: true}
		task.SetCalDAVRuleIntent(ClassifyCalDAVRRule(true, ""))
		require.NoError(t, task.Update(s, &user.User{ID: 1}))
		assert.EqualValues(t, 3, bucketOf(t, s, 1))
	})
}

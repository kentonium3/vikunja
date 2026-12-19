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

package webtests

import (
	"net/http"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskCompletionPolicyPatch guards a v2 PATCH that flips repeats_from_current_date and
// completes in one request: the next occurrence must follow the newly sent policy, not the
// stored one the old rule carried (FR-010).
func TestTaskCompletionPolicyPatch(t *testing.T) {
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)

	run := func(t *testing.T, due time.Time, storedFlag bool, body string) *models.Task {
		t.Helper()
		e, err := setupTestEnv()
		require.NoError(t, err)
		t.Cleanup(models.PinEngineClockForTests(now))
		seedStoredRule(t, 1, "FREQ=DAILY;INTERVAL=1")
		s := db.NewSession()
		_, err = s.ID(1).Cols("due_date", "repeats_from_current_date").Update(&models.Task{DueDate: due, RepeatsFromCurrentDate: storedFlag})
		require.NoError(t, err)
		require.NoError(t, s.Commit())
		require.NoError(t, s.Close())

		ruleTextDo(t, e, http.MethodPatch, "/api/v2/tasks/1", body, humaTokenFor(t, &testuser1), ruleTextMerge, http.StatusOK)
		task, _ := readRestoreTask(t)
		return task
	}

	t.Run("false to true steps from the completion time", func(t *testing.T) {
		task := run(t, time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), false, `{"done":true,"repeats_from_current_date":true}`)
		assert.True(t, time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC).Equal(task.DueDate), "due %v", task.DueDate)
	})

	t.Run("true to false steps from the stored due date", func(t *testing.T) {
		task := run(t, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), true, `{"done":true,"repeats_from_current_date":false}`)
		assert.True(t, time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC).Equal(task.DueDate), "due %v", task.DueDate)
	})
}

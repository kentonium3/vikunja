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
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	restoreTaskPath   = "/api/v2/tasks/1"
	restoreDescBefore = `<ul data-type="taskList"><li data-checked="true" data-type="taskItem"><p>buy milk</p></li></ul>`
	restoreConflict   = "The task changed after completion; its previous state was not restored."
)

var (
	restoreDue       = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	restorePriorDone = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
)

// seedRestoreTask stores task 1 as an open recurring occurrence with a prior non-zero done_at, a
// checked checklist and two reminders (one absolute, one relative to the due date), the state a
// completion has to put back exactly.
func seedRestoreTask(t *testing.T, rule string) (*echo.Echo, string) {
	t.Helper()
	e, err := setupTestEnv()
	require.NoError(t, err)
	pin := models.PinEngineClockForTests(time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC))
	t.Cleanup(pin)

	s := db.NewSession()
	defer s.Close()
	_, err = s.ID(1).Cols("repeats", "due_date", "done", "done_at", "description").
		Update(&models.Task{Repeats: rule, DueDate: restoreDue, DoneAt: restorePriorDone, Description: restoreDescBefore})
	require.NoError(t, err)
	_, err = s.Insert(
		&models.TaskReminder{TaskID: 1, Reminder: restoreDue.Add(-48 * time.Hour)},
		&models.TaskReminder{TaskID: 1, Reminder: restoreDue.Add(-time.Hour), RelativeTo: models.ReminderRelationDueDate, RelativePeriod: -3600},
	)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	return e, humaTokenFor(t, &testuser1)
}

// completeAndGetUndo completes task 1 over v2 and returns the server's completion_undo record.
func completeAndGetUndo(t *testing.T, e *echo.Echo, token, body string) map[string]any {
	t.Helper()
	resp := ruleTextDo(t, e, http.MethodPatch, restoreTaskPath, body, token, ruleTextMerge, http.StatusOK)
	undo, ok := resp["completion_undo"].(map[string]any)
	require.True(t, ok, "a recurring v2 completion returns completion_undo: %v", resp)
	return undo
}

func restoreWith(t *testing.T, e *echo.Echo, token string, undo map[string]any) (int, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"completion_restore": undo})
	require.NoError(t, err)
	rec := humaRequest(t, e, http.MethodPatch, restoreTaskPath, string(payload), token, ruleTextMerge)
	return rec.Code, ruleTextBody(t, rec)
}

func readRestoreTask(t *testing.T) (*models.Task, []*models.TaskReminder) {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	task := &models.Task{}
	has, err := s.ID(1).Get(task)
	require.NoError(t, err)
	require.True(t, has)
	reminders := []*models.TaskReminder{}
	require.NoError(t, s.Where("task_id = ?", 1).OrderBy("reminder").Find(&reminders))
	return task, reminders
}

// assertPreCompletionState is the occurrence as seedRestoreTask stored it.
func assertPreCompletionState(t *testing.T, rule string) {
	t.Helper()
	task, reminders := readRestoreTask(t)
	assert.False(t, task.Done)
	assert.Equal(t, rule, task.Repeats)
	assert.True(t, restoreDue.Equal(task.DueDate), "due %v", task.DueDate)
	assert.True(t, restorePriorDone.Equal(task.DoneAt), "the prior done_at is put back, got %v", task.DoneAt)
	assert.Equal(t, restoreDescBefore, task.Description)
	require.Len(t, reminders, 2)
	assert.True(t, restoreDue.Add(-48*time.Hour).Equal(reminders[0].Reminder))
	assert.Equal(t, models.ReminderRelationDueDate, reminders[1].RelativeTo)
	assert.EqualValues(t, -3600, reminders[1].RelativePeriod)
}

// TestTaskCompletionRestore guards the Undo of a recurring completion: it must put back the
// occurrence the server actually completed (COUNT, raw-only DTSTART, prior done_at, checklist,
// reminders) in one write, refuse when the task changed since, and not widen write authority.
func TestTaskCompletionRestore(t *testing.T) {
	t.Run("a stale-tab completion is restored to the occurrence it really completed", func(t *testing.T) {
		// Risk: Undo built from a cached COUNT=3 restores the wrong occurrence while the stored rule was COUNT=2.
		const stored = "FREQ=DAILY;INTERVAL=1;COUNT=2"
		e, token := seedRestoreTask(t, stored)

		undo := completeAndGetUndo(t, e, token, `{"done":true,"repeat":{"freq":"daily","interval":1,"count":3}}`)
		task, _ := readRestoreTask(t)
		require.Equal(t, "FREQ=DAILY;INTERVAL=1;COUNT=1", task.Repeats, "completed the stored COUNT=2, not the cached 3")
		assert.Equal(t, stored, undo["restore"].(map[string]any)["repeats_rrule"])

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assert.NotContains(t, resp, "completion_undo", "a restore response carries no Undo record")
		assertPreCompletionState(t, stored)
	})

	t.Run("a whole-day relative reminder set in another zone is restored to its stored instant", func(t *testing.T) {
		// Risk: Undo recomputed relative reminders in the acting user's zone, so a New York user's
		// "1 day before" (stored 01:00Z, across New York's DST change) came back at 00:00Z after a
		// Berlin collaborator's Undo. Undo promises the captured pre-completion reminders.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=3")
		due := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
		nyDayBefore := time.Date(2027, 3, 14, 1, 0, 0, 0, time.UTC) // Sat 20:00 EST, New York's calendar
		func() {
			s := db.NewSession()
			defer s.Close()
			_, err := s.ID(1).Cols("due_date").Update(&models.Task{DueDate: due})
			require.NoError(t, err)
			_, err = s.Where("task_id = ?", 1).Delete(&models.TaskReminder{})
			require.NoError(t, err)
			_, err = s.Insert(&models.TaskReminder{TaskID: 1, Reminder: nyDayBefore, RelativeTo: models.ReminderRelationDueDate, RelativePeriod: -86400})
			require.NoError(t, err)
			_, err = s.Table("users").Where("id = ?", testuser1.ID).Update(map[string]any{"timezone": "Europe/Berlin"})
			require.NoError(t, err)
			require.NoError(t, s.Commit())
		}()

		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)

		task, reminders := readRestoreTask(t)
		assert.True(t, due.Equal(task.DueDate), "due %v", task.DueDate)
		require.Len(t, reminders, 1)
		assert.True(t, nyDayBefore.Equal(reminders[0].Reminder), "restored reminder %v, want %v", reminders[0].Reminder.UTC(), nyDayBefore)
	})

	t.Run("a COUNT-exhausted completion is restored with its cleared rule", func(t *testing.T) {
		// Risk: exhaustion clears the raw rule; Undo must bring the series back, not leave it done.
		const stored = "FREQ=DAILY;INTERVAL=1;COUNT=1"
		e, token := seedRestoreTask(t, stored)

		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		task, _ := readRestoreTask(t)
		require.True(t, task.Done)
		require.Empty(t, task.Repeats)

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assertPreCompletionState(t, stored)
	})

	t.Run("an UNTIL-exhausted completion keeps its rule and is reopened by Undo", func(t *testing.T) {
		// Risk: UNTIL exhaustion retains the raw rule on the done task; the expected state must match it.
		const stored = "FREQ=DAILY;INTERVAL=1;UNTIL=20261201T090000Z"
		e, token := seedRestoreTask(t, stored)

		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		task, _ := readRestoreTask(t)
		require.True(t, task.Done)
		require.Equal(t, stored, task.Repeats)

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assertPreCompletionState(t, stored)
	})

	t.Run("a stored DTSTART comes back with the restored COUNT", func(t *testing.T) {
		// Risk: the projection cannot carry DTSTART; Undo must restore the exact raw rule.
		const stored = "DTSTART:20261201T090000Z\nRRULE:FREQ=DAILY;COUNT=3"
		e, token := seedRestoreTask(t, stored)

		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		task, _ := readRestoreTask(t)
		require.Contains(t, task.Repeats, "COUNT=2")
		require.Contains(t, task.Repeats, "DTSTART:20261201T090000Z")

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assertPreCompletionState(t, stored)
	})

	t.Run("a restore is validated like other writes", func(t *testing.T) {
		// Risk: the record is unsigned, so restore may hold anything the client likes.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		restore := undo["restore"].(map[string]any)
		completed, _ := readRestoreTask(t)

		rule := restore["repeats_rrule"]
		restore["repeats_rrule"] = "FREQ=SECONDLY;BYMONTH=2;BYMONTHDAY=30"
		code, resp := restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusBadRequest, code, resp)

		restore["repeats_rrule"] = rule
		reminder := restore["reminders"].([]any)[0].(map[string]any)
		reminder["relative_to"], reminder["relative_period"] = "x", 1
		code, resp = restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusBadRequest, code, resp)

		task, _ := readRestoreTask(t)
		assert.Equal(t, completed.Repeats, task.Repeats)
		assert.True(t, completed.DueDate.Equal(task.DueDate))
	})

	t.Run("a stored COUNT with UNTIL comes back", func(t *testing.T) {
		const stored = "FREQ=DAILY;COUNT=3;UNTIL=20401231T000000Z"
		e, token := seedRestoreTask(t, stored)
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assertPreCompletionState(t, stored)
	})

	t.Run("a relevant edit after completion refuses the restore and changes nothing", func(t *testing.T) {
		// Risk: a stale Undo overwrites newer work.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		ruleTextDo(t, e, http.MethodPatch, restoreTaskPath, `{"due_date":"2027-01-01T09:00:00Z"}`, token, ruleTextMerge, http.StatusOK)
		before, remindersBefore := readRestoreTask(t)

		code, resp := restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusConflict, code)
		assert.InDelta(t, 4046, resp["code"], 0)
		assert.Contains(t, resp["detail"], restoreConflict)
		after, remindersAfter := readRestoreTask(t)
		assert.Equal(t, before.Repeats, after.Repeats)
		assert.True(t, before.DueDate.Equal(after.DueDate))
		assert.Equal(t, before.Updated, after.Updated, "no write happened")
		assert.Len(t, remindersAfter, len(remindersBefore))
	})

	t.Run("an unrelated edit after completion survives the restore", func(t *testing.T) {
		// Risk: Undo restoring the whole old task would overwrite unrelated work.
		const stored = "FREQ=DAILY;INTERVAL=1;COUNT=2"
		e, token := seedRestoreTask(t, stored)
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		ruleTextDo(t, e, http.MethodPatch, restoreTaskPath, `{"title":"renamed meanwhile"}`, token, ruleTextMerge, http.StatusOK)

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		task, _ := readRestoreTask(t)
		assert.Equal(t, "renamed meanwhile", task.Title)
		assert.Equal(t, stored, task.Repeats)
	})

	t.Run("a read-only collaborator who can read the task cannot restore", func(t *testing.T) {
		// Risk: AutoPatch's GET permits the read; the write check must still refuse restore.
		e, _ := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		// Task 32 is in project 3, shared read-only with user 1.
		token := humaTokenFor(t, &testuser1)
		const path = "/api/v2/tasks/32"
		ruleTextDo(t, e, http.MethodGet, path, "", token, "", http.StatusOK)
		undo := map[string]any{
			"task_id": 32,
			"expected": map[string]any{
				"project_id": 3, "done": false, "done_at": "0001-01-01T00:00:00Z", "due_date": "0001-01-01T00:00:00Z",
				"start_date": "0001-01-01T00:00:00Z", "end_date": "0001-01-01T00:00:00Z", "description": "", "reminders": []any{},
				"repeats_rrule": "", "repeats_from_current_date": false,
			},
			"restore": map[string]any{
				"done": false, "done_at": "0001-01-01T00:00:00Z", "due_date": "0001-01-01T00:00:00Z",
				"start_date": "0001-01-01T00:00:00Z", "end_date": "0001-01-01T00:00:00Z", "description": "", "reminders": []any{},
				"repeats_rrule": "FREQ=DAILY;COUNT=2", "repeats_from_current_date": false,
			},
		}
		payload, err := json.Marshal(map[string]any{"completion_restore": undo})
		require.NoError(t, err)
		rec := humaRequest(t, e, http.MethodPatch, path, string(payload), token, ruleTextMerge)
		assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	})

	t.Run("a task id that differs from the URL is invalid data", func(t *testing.T) {
		// Risk: a record captured for another task must not be applied to this one.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		undo["task_id"] = 2
		code, resp := restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusBadRequest, code)
		assert.InDelta(t, models.ErrCodeInvalidData, resp["code"], 0)
	})

	t.Run("a record missing a required member is a schema error", func(t *testing.T) {
		// Risk: a missing member silently becoming zero/false/empty and restoring a wrong state.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		delete(undo["restore"].(map[string]any), "description")
		code, _ := restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusUnprocessableEntity, code)
	})

	t.Run("a null reminders snapshot is a schema error and keeps the reminders", func(t *testing.T) {
		// Risk: a null array reaching persistence as [] would silently delete the task's reminders.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		_, before := readRestoreTask(t)
		undo["restore"].(map[string]any)["reminders"] = nil
		code, _ := restoreWith(t, e, token, undo)
		assert.Equal(t, http.StatusUnprocessableEntity, code)
		_, after := readRestoreTask(t)
		require.Len(t, after, 2)
		assert.Len(t, after, len(before))
	})

	t.Run("a restore returns the populated write response", func(t *testing.T) {
		// Risk: a raw row as the response loses identifier and associations the UI renders.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		fresh := ruleTextDo(t, e, http.MethodGet, restoreTaskPath, "", token, "", http.StatusOK)
		assert.NotEmpty(t, fresh["identifier"])
		assert.Equal(t, fresh["identifier"], resp["identifier"])
		assert.NotEmpty(t, fresh["labels"], "task 1 has labels in the fixtures")
		assert.Equal(t, fresh["labels"], resp["labels"])
	})

	t.Run("completing the final occurrence before UNTIL returns an Undo that restores", func(t *testing.T) {
		// Risk: the engine reports no occurrence left (next day is past UNTIL), a genuine end of the series;
		// withholding the Undo record there strands the user with a completed series they cannot reopen.
		const stored = "FREQ=DAILY;INTERVAL=1;UNTIL=20261220T100000Z"
		e, token := seedRestoreTask(t, stored)
		t.Cleanup(models.PinEngineClockForTests(time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)))

		undo := completeAndGetUndo(t, e, token, `{"done":true}`)
		task, _ := readRestoreTask(t)
		require.True(t, task.Done, "no occurrence is left before UNTIL")

		code, resp := restoreWith(t, e, token, undo)
		require.Equal(t, http.StatusOK, code, resp)
		assertPreCompletionState(t, stored)
	})

	t.Run("a refused completion returns no completion_undo", func(t *testing.T) {
		// Risk: an Undo record for a completion the engine did not advance or end would "restore" a task it left alone.
		long := "FREQ=YEARLY;COUNT=3;UNTIL=20400101;BYYEARDAY=1"
		for i := 2; len(long)+len(","+strconv.Itoa(i)) <= 498; i++ {
			long += "," + strconv.Itoa(i)
		}
		e, token := seedRestoreTask(t, long)
		resp := ruleTextDo(t, e, http.MethodPatch, restoreTaskPath, `{"done":true}`, token, ruleTextMerge, http.StatusOK)
		task, _ := readRestoreTask(t)
		require.True(t, task.Done, "the oversized decrement is refused, the task stays done")
		assert.NotContains(t, resp, "completion_undo")
	})

	t.Run("an ordinary higher COUNT echo stays stale", func(t *testing.T) {
		// Control: only a matched restore may raise COUNT; the stale-COUNT protection is unchanged.
		e, token := seedRestoreTask(t, "FREQ=DAILY;INTERVAL=1;COUNT=2")
		ruleTextDo(t, e, http.MethodPatch, restoreTaskPath, `{"repeat":{"freq":"daily","interval":1,"count":3}}`, token, ruleTextMerge, http.StatusOK)
		task, _ := readRestoreTask(t)
		assert.Equal(t, "FREQ=DAILY;INTERVAL=1;COUNT=2", task.Repeats)
	})
}

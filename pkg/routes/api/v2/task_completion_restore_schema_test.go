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

package apiv2

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskCompletionRestoreSchema guards the generated contract the frontend compiles against: a
// record member that Huma left optional would let a missing or null member silently become a zero
// value and restore the wrong state. Only the outer directive and response record are optional,
// the directive is write-only, the record read-only, and the 409 is documented.
func TestTaskCompletionRestoreSchema(t *testing.T) {
	r := newRuleTextSchemas(t)

	directive := r.request("tasks-update").Properties["completion_restore"]
	require.NotNil(t, directive)
	assert.True(t, directive.WriteOnly)
	assert.NotContains(t, r.request("tasks-update").Required, "completion_restore", "the directive is optional")
	undo := r.response("tasks-update", "200").Properties["completion_undo"]
	require.NotNil(t, undo)
	assert.True(t, undo.ReadOnly)
	assert.NotContains(t, r.response("tasks-update", "200").Required, "completion_undo")
	assert.NotContains(t, r.response("tasks-read", "200").Properties, "completion_undo", "GET never carries the record")

	state := []string{"description", "done", "done_at", "due_date", "end_date", "repeats_from_current_date", "repeats_rrule", "reminders", "start_date"}
	record := r.resolve(directive)
	assert.ElementsMatch(t, []string{"expected", "restore", "task_id"}, record.Required)
	expected := r.resolve(record.Properties["expected"])
	assert.ElementsMatch(t, append([]string{"project_id"}, state...), expected.Required)
	restore := r.resolve(record.Properties["restore"])
	assert.ElementsMatch(t, state, restore.Required)
	assert.NotContains(t, restore.Properties, "project_id", "a restore never moves the task")
	assert.False(t, r.resolve(restore.Properties["reminders"]).Nullable, "a null snapshot would delete the reminders")
	assert.False(t, r.resolve(expected.Properties["reminders"]).Nullable)
	reminder := r.resolve(r.resolve(restore.Properties["reminders"]).Items)
	assert.ElementsMatch(t, []string{"reminder", "relative_period", "relative_to"}, reminder.Required)

	assert.True(t, slices.Contains(statusCodes(r.op("tasks-update").Responses), strconv.Itoa(http.StatusConflict)), "409 is documented on the single-task update")
}

func statusCodes[V any](responses map[string]V) []string {
	codes := make([]string, 0, len(responses))
	for code := range responses {
		codes = append(codes, code)
	}
	return codes
}

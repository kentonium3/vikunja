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

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Strict RFC 5545 rules on v2 writes (harness#148 part 2), through the real v2 router. The
// model decision table is TestStrictRule; these own what only HTTP shows: that every v2 task
// writer marks its tasks, the problem shape, and the web app's real save body.
const strictWeeklyMonthDay = "Invalid RRULE: BYMONTHDAY=1 cannot be used with FREQ=WEEKLY; " +
	"choose another frequency, or use BYDAY to pick weekdays (RFC 5545 section 3.3.10)"

var strictRepeat = map[string]any{"freq": "weekly", "interval": 1, "by_month_day": []int{1}}

func TestStrictRuleV2(t *testing.T) {
	// Risk: a v2 handler that writes tasks without marking them leaves the #148 hole open.
	t.Run("single create refused, nothing stored", func(t *testing.T) {
		e := zoneSetup(t)
		token := humaTokenFor(t, &testuser1)
		body := marshal(t, map[string]any{"title": "strict create", "repeat": strictRepeat})
		rec := humaRequest(t, e, http.MethodPost, "/api/v2/projects/1/tasks", body, token, "")
		status, code, detail := occProblem(t, rec)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, 2002, code)
		assert.Equal(t, strictWeeklyMonthDay, detail)
		db.AssertMissing(t, "tasks", map[string]any{"title": "strict create"})
	})
	t.Run("bulk create refused atomically", func(t *testing.T) {
		e := zoneSetup(t)
		token := humaTokenFor(t, &testuser1)
		body := marshal(t, map[string]any{"tasks": []map[string]any{
			{"title": "strict bulk ok"},
			{"title": "strict bulk bad", "repeat": strictRepeat},
		}})
		status, code, detail := occProblem(t, humaRequest(t, e, http.MethodPost, "/api/v2/projects/1/tasks/bulk", body, token, ""))
		assert.Equal(t, http.StatusBadRequest, status)
		// Bulk create reports every invalid task the same way: its own code and the task's index.
		assert.Equal(t, models.ErrCodeInvalidTaskInBulkCreation, code)
		assert.Equal(t, "The task at index 1 is invalid: "+strictWeeklyMonthDay, detail)
		db.AssertMissing(t, "tasks", map[string]any{"title": "strict bulk ok"})
	})
	t.Run("bulk update refused, rules unchanged", func(t *testing.T) {
		e := zoneSetup(t)
		token := humaTokenFor(t, &testuser1)
		seedStoredRule(t, 1, "FREQ=DAILY")
		seedStoredRule(t, 3, "FREQ=DAILY")
		body := marshal(t, map[string]any{"task_ids": []int64{1, 3}, "fields": []string{"repeat"},
			"values": map[string]any{"repeat": strictRepeat}})
		status, code, detail := occProblem(t, humaRequest(t, e, http.MethodPut, "/api/v2/tasks/bulk", body, token, ""))
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, 2002, code)
		assert.Equal(t, strictWeeklyMonthDay, detail)
		assert.Equal(t, "FREQ=DAILY", storedRule(t, 1))
		assert.Equal(t, "FREQ=DAILY", storedRule(t, 3))
	})
	t.Run("preview refuses what saving refuses", func(t *testing.T) {
		e := zoneSetup(t)
		token := humaTokenFor(t, &testuser1)
		status, code, detail := occProblem(t, occPreview(t, e, token, map[string]any{"repeat": strictRepeat, "due_date": occAnchor, "count": 2}))
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, 2002, code)
		assert.Equal(t, strictWeeklyMonthDay, detail)
	})
	// Risk (FR-007): v1 clients start failing on rules they could always save.
	t.Run("v1 still accepts the rule", func(t *testing.T) {
		e := zoneSetup(t)
		token := humaTokenFor(t, &testuser1)
		body := marshal(t, map[string]any{"title": "v1 legacy", "repeat": strictRepeat})
		rec := humaRequest(t, e, http.MethodPost, "/api/v1/tasks/1", body, token, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "FREQ=WEEKLY;INTERVAL=1;BYMONTHDAY=1", storedRule(t, 1))
	})
	// Risk (FR-004, the lead's check): the web app's title save of a task whose stored rule is
	// legacy is refused. The body is taskPatchBody's: an add op per writable field, repeat being
	// the read-back projection without read_only.
	for _, rule := range []string{"FREQ=WEEKLY;BYMONTHDAY=1", "FREQ=YEARLY;BYEASTER=1"} {
		t.Run("web app title save of legacy "+rule, func(t *testing.T) {
			e := zoneSetup(t)
			token := humaTokenFor(t, &testuser1)
			seedStoredRule(t, 1, rule)
			read := ruleTextRead(t, e, token, "/api/v2/tasks/1")
			var ops []map[string]any
			for _, field := range []string{"title", "description", "done", "due_date", "start_date", "end_date",
				"priority", "hex_color", "percent_done", "repeat", "repeats_from_current_date", "is_favorite",
				"bucket_id", "project_id", "reminders", "cover_image_attachment_id"} {
				value, ok := read[field]
				if !ok {
					continue
				}
				if field == "repeat" {
					if repeat, isMap := value.(map[string]any); isMap {
						delete(repeat, "read_only")
					}
				}
				if field == "title" {
					value = "renamed legacy"
				}
				ops = append(ops, map[string]any{"op": "add", "path": "/" + field, "value": value})
			}
			rec := humaRequest(t, e, http.MethodPatch, "/api/v2/tasks/1", marshal(t, ops), token, ruleTextJSONPatch)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, rule, storedRule(t, 1))
			assert.Equal(t, "renamed legacy", zoneStoredTask(t, 1).Title)
		})
	}
}

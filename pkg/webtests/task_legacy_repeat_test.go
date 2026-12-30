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
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Clients of the pre-RRULE API (repeat_after/repeat_mode), on task #1 of user1.

func legacySetup(t *testing.T, rule, due string) (*echo.Echo, string) {
	t.Helper()
	e, err := setupTestEnv()
	require.NoError(t, err)
	d, err := time.Parse(time.RFC3339, due)
	require.NoError(t, err)
	s := db.NewSession()
	defer s.Close()
	_, err = s.ID(1).Cols("repeats", "due_date").Update(&models.Task{Repeats: rule, DueDate: d})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	return e, humaTokenFor(t, &testuser1)
}

func legacyDo(t *testing.T, e *echo.Echo, token, method, path, body string, want int) map[string]any {
	t.Helper()
	contentType := ""
	if method == http.MethodPatch {
		contentType = "application/merge-patch+json"
	}
	rec := humaRequest(t, e, method, path, body, token, contentType)
	require.Equal(t, want, rec.Code, rec.Body.String())
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return out
}

func legacyJSON(t *testing.T, body map[string]any) string {
	t.Helper()
	out, err := json.Marshal(body)
	require.NoError(t, err)
	return string(out)
}

func legacyTaskRow(t *testing.T, id int64) *models.Task {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	task := &models.Task{}
	has, err := s.ID(id).Get(task)
	require.NoError(t, err)
	require.True(t, has)
	return task
}

func TestLegacyRepeatOldClientKeepsComplexRule(t *testing.T) {
	rules := []struct{ name, rule, due, next string }{
		{"weekdays", "FREQ=WEEKLY;BYDAY=MO,TU,FR", "2030-01-07T07:00:00Z", "2030-01-08T07:00:00Z"},
		{"first saturday", "FREQ=MONTHLY;BYDAY=+1SA", "2030-01-05T07:00:00Z", "2030-02-02T07:00:00Z"},
		{"last weekday", "FREQ=MONTHLY;BYSETPOS=-1;BYDAY=MO,TU,WE,TH,FR", "2030-01-31T07:00:00Z", "2030-02-28T07:00:00Z"},
	}
	// Each client reads the task and sends it back whole, or as a patch.
	clients := []struct {
		name, method, path string
		body               func(map[string]any)
	}{
		{"v1 raw echo", http.MethodPost, "/api/v1/tasks/1", func(map[string]any) {}},
		{"v1 typed", http.MethodPost, "/api/v1/tasks/1", func(b map[string]any) {
			delete(b, "repeat")
			delete(b, "repeats_from_current_date")
		}},
		{"v1 typed without mode", http.MethodPost, "/api/v1/tasks/1", func(b map[string]any) {
			delete(b, "repeat")
			delete(b, "repeat_mode")
		}},
		{"v1 null pair", http.MethodPost, "/api/v1/tasks/1", func(b map[string]any) {
			delete(b, "repeat")
			b["repeat_after"] = nil
		}},
		{"v2 raw echo", http.MethodPut, "/api/v2/tasks/1", func(map[string]any) {}},
		{"v2 typed", http.MethodPut, "/api/v2/tasks/1", func(b map[string]any) {
			delete(b, "repeat")
			delete(b, "repeats_rrule")
		}},
		{"v2 patch", http.MethodPatch, "/api/v2/tasks/1", func(b map[string]any) {
			for k := range b {
				if k != "done" && k != "title" {
					delete(b, k)
				}
			}
		}},
	}
	for _, r := range rules {
		for _, c := range clients {
			for _, field := range []string{"done", "title"} {
				t.Run(r.name+"/"+c.name+"/"+field, func(t *testing.T) {
					e, token := legacySetup(t, r.rule, r.due)
					body := legacyDo(t, e, token, http.MethodGet, "/api/v1/tasks/1", "", http.StatusOK)
					if c.path == "/api/v2/tasks/1" {
						body = legacyDo(t, e, token, http.MethodGet, c.path, "", http.StatusOK)
					}
					assert.InDelta(t, 0, body["repeat_after"], 0)
					assert.InDelta(t, 0, body["repeat_mode"], 0)
					delete(body, "$schema")
					if field == "done" {
						body["done"] = true
					} else {
						body["title"] = "renamed"
					}
					c.body(body)
					legacyDo(t, e, token, c.method, c.path, legacyJSON(t, body), http.StatusOK)

					row := legacyTaskRow(t, 1)
					assert.Equal(t, r.rule, row.Repeats)
					want := r.due
					if field == "done" {
						want = r.next
						assert.False(t, row.Done)
					}
					assert.Equal(t, want, row.DueDate.UTC().Format(time.RFC3339))
				})
			}
		}
	}
}

// The bodies of the current app: encodeNewTask and encodeTaskChanges.
func TestLegacyRepeatAppCreateAndEdit(t *testing.T) {
	newTask := func(after, mode int) string {
		return fmt.Sprintf(`{"title":"app","description":"","due_date":"2030-01-07T07:00:00.000Z","priority":0,"percent_done":0,"hex_color":"","repeat_after":%d,"repeat_mode":%d,"is_favorite":false}`, after, mode)
	}
	creates := []struct {
		after, mode int
		rule        string
		fromCurrent bool
	}{
		{0, 0, "", false},
		{86400, 0, "FREQ=DAILY;INTERVAL=1", false},
		{1209600, 2, "FREQ=WEEKLY;INTERVAL=2", true},
		{0, 1, "FREQ=MONTHLY;INTERVAL=1", false},
		{0, 2, "", false},
	}
	for version, c := range map[string]struct{ method, path string }{
		"v1": {http.MethodPut, "/api/v1/projects/1/tasks"},
		"v2": {http.MethodPost, "/api/v2/projects/1/tasks"},
	} {
		for _, tc := range creates {
			t.Run(fmt.Sprintf("%s create %d %d", version, tc.after, tc.mode), func(t *testing.T) {
				e, token := legacySetup(t, "", "2030-01-07T07:00:00Z")
				body := legacyDo(t, e, token, c.method, c.path, newTask(tc.after, tc.mode), http.StatusCreated)
				row := legacyTaskRow(t, int64(body["id"].(float64)))
				assert.Equal(t, tc.rule, row.Repeats)
				assert.Equal(t, tc.fromCurrent, row.RepeatsFromCurrentDate)
				if tc.rule != "" {
					assert.InDelta(t, tc.after, body["repeat_after"], 0)
					assert.InDelta(t, tc.mode, body["repeat_mode"], 0)
				}
			})
		}
	}

	edits := []struct {
		name, stored, patch, rule string
		fromCurrent               bool
	}{
		{"set on plain task", "", `{"repeat_after":3600,"repeat_mode":0}`, "FREQ=HOURLY;INTERVAL=1", false},
		{"change interval", "FREQ=DAILY", `{"repeat_after":172800,"repeat_mode":0}`, "FREQ=DAILY;INTERVAL=2", false},
		{"from completion", "FREQ=DAILY", `{"repeat_after":86400,"repeat_mode":2}`, "FREQ=DAILY;INTERVAL=1", true},
		{"turn off", "FREQ=DAILY", `{"repeat_after":0,"repeat_mode":0}`, "", false},
		{"turn monthly off", "FREQ=MONTHLY", `{"repeat_after":0,"repeat_mode":0}`, "", false},
		{"replace complex", "FREQ=WEEKLY;BYDAY=MO,TU", `{"repeat_after":604800,"repeat_mode":0}`, "FREQ=WEEKLY;INTERVAL=1", false},
		{"unchanged complex", "FREQ=WEEKLY;BYDAY=MO,TU", `{"repeat_after":0,"repeat_mode":0,"title":"x"}`, "FREQ=WEEKLY;BYDAY=MO,TU", false},
		{"repeat wins", "FREQ=DAILY", `{"repeat_after":3600,"repeat":{"freq":"yearly"}}`, "FREQ=YEARLY", false},
		{"rule text wins", "FREQ=DAILY", `{"repeat_after":3600,"repeats_rrule":"FREQ=YEARLY"}`, "FREQ=YEARLY", false},
		{"repeat null", "FREQ=DAILY", `{"repeat":null}`, "", false},
		{"empty rule text", "FREQ=DAILY", `{"repeats_rrule":""}`, "", false},
	}
	for _, tc := range edits {
		t.Run("v2 patch "+tc.name, func(t *testing.T) {
			e, token := legacySetup(t, tc.stored, "2030-01-07T07:00:00Z")
			legacyDo(t, e, token, http.MethodPatch, "/api/v2/tasks/1", tc.patch, http.StatusOK)
			row := legacyTaskRow(t, 1)
			rule := row.Repeats
			if tc.name == "repeat wins" {
				rule = strings.TrimSuffix(rule, ";INTERVAL=1")
			}
			assert.Equal(t, tc.rule, rule)
			assert.Equal(t, tc.fromCurrent, row.RepeatsFromCurrentDate)
		})
		// The current app on v1: the task as read, the changes on top.
		t.Run("v1 overlay "+tc.name, func(t *testing.T) {
			if tc.name == "rule text wins" || tc.name == "empty rule text" {
				return // v2 only
			}
			e, token := legacySetup(t, tc.stored, "2030-01-07T07:00:00Z")
			body := legacyDo(t, e, token, http.MethodGet, "/api/v1/tasks/1", "", http.StatusOK)
			require.NoError(t, json.Unmarshal([]byte(tc.patch), &body))
			legacyDo(t, e, token, http.MethodPost, "/api/v1/tasks/1", legacyJSON(t, body), http.StatusOK)
			row := legacyTaskRow(t, 1)
			assert.Equal(t, tc.rule, row.Repeats)
			assert.Equal(t, tc.fromCurrent, row.RepeatsFromCurrentDate)
		})
	}
}

func TestLegacyRepeatFullReplace(t *testing.T) {
	const due = "2030-01-07T07:00:00Z"
	for name, tc := range map[string]struct{ method, path, body, rule string }{
		"v1 without any key keeps":   {http.MethodPost, "/api/v1/tasks/1", `{"title":"x"}`, "FREQ=DAILY"},
		"v1 explicit null removes":   {http.MethodPost, "/api/v1/tasks/1", `{"title":"x","repeat":null}`, ""},
		"v2 put without any removes": {http.MethodPut, "/api/v2/tasks/1", `{"title":"x"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, token := legacySetup(t, "FREQ=DAILY", due)
			legacyDo(t, e, token, tc.method, tc.path, tc.body, http.StatusOK)
			assert.Equal(t, tc.rule, legacyTaskRow(t, 1).Repeats)
		})
	}
}

func TestLegacyRepeatBadValues(t *testing.T) {
	for _, pair := range []string{
		`"repeat_after":-1`, `"repeat_after":315360001`, `"repeat_after":9223372036854775807`, `"repeat_mode":3`, `"repeat_mode":-1`,
	} {
		t.Run(pair, func(t *testing.T) {
			e, token := legacySetup(t, "FREQ=DAILY", "2030-01-07T07:00:00Z")
			legacyDo(t, e, token, http.MethodPost, "/api/v1/tasks/1", `{"title":"x",`+pair+`}`, http.StatusBadRequest)
			legacyDo(t, e, token, http.MethodPatch, "/api/v2/tasks/1", `{`+pair+`}`, http.StatusBadRequest)
			legacyDo(t, e, token, http.MethodPost, "/api/v2/projects/1/tasks", `{"title":"x",`+pair+`}`, http.StatusBadRequest)
			assert.Equal(t, "FREQ=DAILY", legacyTaskRow(t, 1).Repeats)
		})
	}
	t.Run("beyond int64", func(t *testing.T) {
		e, token := legacySetup(t, "FREQ=DAILY", "2030-01-07T07:00:00Z")
		for _, path := range []string{"/api/v1/tasks/1", "/api/v2/tasks/1"} {
			method := http.MethodPost
			if path == "/api/v2/tasks/1" {
				method = http.MethodPut
			}
			rec := humaRequest(t, e, method, path, `{"title":"x","repeat_after":1e30}`, token, "")
			assert.Contains(t, []int{http.StatusBadRequest, http.StatusUnprocessableEntity}, rec.Code, rec.Body.String())
		}
	})
}

func TestLegacyRepeatBulkUpdate(t *testing.T) {
	for _, version := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/tasks/bulk"},
		{http.MethodPost, "/api/v2/tasks/bulk"},
	} {
		if version.path == "/api/v2/tasks/bulk" {
			version.method = http.MethodPut
		}
		for name, tc := range map[string]struct {
			fields, values, rule string
		}{
			"title":           {`["title"]`, `{"title":"x","repeat_after":3600}`, "FREQ=WEEKLY;BYDAY=MO,TU"},
			"unchanged pair":  {`["repeat_after","repeat_mode"]`, `{"repeat_after":0,"repeat_mode":0}`, "FREQ=WEEKLY;BYDAY=MO,TU"},
			"new pair":        {`["repeat_after"]`, `{"repeat_after":86400}`, "FREQ=DAILY;INTERVAL=1"},
			"repeat and pair": {`["repeat","repeat_after"]`, `{"repeat":{"freq":"yearly"},"repeat_after":86400}`, "FREQ=YEARLY"},
		} {
			t.Run(version.path+" "+name, func(t *testing.T) {
				e, token := legacySetup(t, "FREQ=WEEKLY;BYDAY=MO,TU", "2030-01-07T07:00:00Z")
				legacyDo(t, e, token, version.method, version.path,
					`{"task_ids":[1],"fields":`+tc.fields+`,"values":`+tc.values+`}`, http.StatusOK)
				assert.Equal(t, tc.rule, legacyTaskRow(t, 1).Repeats)
			})
		}
	}
}

func TestLegacyRepeatOnListsAndRelatedTasks(t *testing.T) {
	// Task 29 has task 1 as a related task in the fixtures.
	e, token := legacySetup(t, "FREQ=DAILY", "2030-01-07T07:00:00Z")
	for _, path := range []string{"/api/v1/projects/1/tasks", "/api/v2/projects/1/tasks", "/api/v1/tasks/29", "/api/v2/tasks/29"} {
		rec := humaRequest(t, e, http.MethodGet, path, "", token, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"repeat_after":86400,"repeat_mode":0`, path)
	}
}

// Old clients do not send repeats_from_current_date, mode 2 stands for it.
func TestLegacyRepeatKeepsFromCurrentDate(t *testing.T) {
	for name, tc := range map[string]struct{ method, path, body string }{
		"v1 legacy app": {http.MethodPost, "/api/v1/tasks/1", `{"title":"x","due_date":"2030-01-07T07:00:00Z","repeat_after":86400}`},
		"v1 echo":       {http.MethodPost, "/api/v1/tasks/1", `{"title":"x","repeat_after":86400,"repeat_mode":2}`},
		"v2 put":        {http.MethodPut, "/api/v2/tasks/1", `{"title":"x","repeat_after":86400,"repeat_mode":2}`},
		"v2 patch":      {http.MethodPatch, "/api/v2/tasks/1", `{"due_date":"2030-01-09T07:00:00Z"}`},
	} {
		t.Run(name, func(t *testing.T) {
			e, token := legacySetup(t, "FREQ=DAILY", "2030-01-07T07:00:00Z")
			legacyDo(t, e, token, http.MethodPatch, "/api/v2/tasks/1", `{"repeats_from_current_date":true}`, http.StatusOK)
			legacyDo(t, e, token, tc.method, tc.path, tc.body, http.StatusOK)
			row := legacyTaskRow(t, 1)
			assert.Equal(t, "FREQ=DAILY", row.Repeats)
			assert.True(t, row.RepeatsFromCurrentDate)
		})
	}
}

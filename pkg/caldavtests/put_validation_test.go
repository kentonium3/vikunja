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

package caldavtests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/auth"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	unsupportedSetError = `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<D:error xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:CS="http://calendarserver.org/ns/">` +
		`<C:valid-calendar-object-resource/></D:error>`
	rejectLabel = "reject-set-label"
)

func rawTodo(uid string, lines ...string) string {
	all := append([]string{"BEGIN:VTODO", "UID:" + uid, "DTSTAMP:20300101T000000Z", "SUMMARY:Reject set", "DUE:20300105T100000Z"}, lines...)
	return strings.Join(append(all, "END:VTODO"), "\r\n") + "\r\n"
}

func rawCalendar(components ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n" + strings.Join(components, "") + "END:VCALENDAR\r\n"
}

// getBody is the GET representation of a task or fails the test.
func getBody(t *testing.T, e *echo.Echo, path string) string {
	t.Helper()
	rec := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, rec.Code, "Body:\n%s", rec.Body.String())
	return rec.Body.String()
}

// rruleLine is the single RRULE line of a rendered VTODO, "" when there is none.
func rruleLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "RRULE:") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// assertIntendedMutation reads the created or updated task back over CalDAV: the accepted PUT's title,
// due date and label are what the control sent.
func assertIntendedMutation(t *testing.T, e *echo.Echo, path string) {
	t.Helper()
	body := getBody(t, e, path)
	assert.Contains(t, body, "\nSUMMARY:Reject set\n")
	assert.Contains(t, body, "\nDUE:20300105T100000Z\n")
	assert.Contains(t, body, rejectLabel)
}

// taskState is everything a rejected update must leave alone.
type taskState struct {
	Title, Description, Repeats string
	Due                         int64
	Labels, Reminders, Related  int
	Done                        bool
}

func stateOf(t *testing.T, uid string) taskState {
	t.Helper()
	task := storedTask(t, uid)
	related := 0
	for _, r := range task.RelatedTasks {
		related += len(r)
	}
	return taskState{
		Title: task.Title, Description: task.Description, Repeats: task.Repeats, Due: task.DueDate.Unix(),
		Labels: len(task.Labels), Reminders: len(task.Reminders), Related: related, Done: task.Done,
	}
}

// Every rejected mutation has a control on the same route, with the same authorization and the same
// create-or-update path, that differs only in the refused property and succeeds.
func TestPUTRejectsUnsupportedRecurrenceSets(t *testing.T) {
	const (
		updatePath = taskHref
		createBase = "/dav/projects/36/"
	)
	// body builds the calendar for a UID, with the refused property present or, for the control, absent.
	type bodyFn func(uid string, refused bool) string
	withProp := func(prop string) bodyFn {
		return func(uid string, refused bool) string {
			lines := []string{"CATEGORIES:" + rejectLabel}
			if refused {
				lines = append(lines, prop)
			}
			return rawCalendar(rawTodo(uid, lines...))
		}
	}
	laterTodo := func(prop string) bodyFn {
		return func(uid string, refused bool) string {
			later := rawTodo(uid + "-later")
			if refused {
				later = rawTodo(uid+"-later", prop)
			}
			return rawCalendar(rawTodo(uid, "CATEGORIES:"+rejectLabel), later)
		}
	}
	// An exception shares its master's UID. The control is the master alone: only the refused
	// component differs.
	exceptionOrder := func(masterFirst bool) bodyFn {
		return func(uid string, refused bool) string {
			master := rawTodo(uid, "CATEGORIES:"+rejectLabel)
			if !refused {
				return rawCalendar(master)
			}
			exception := rawTodo(uid, "RECURRENCE-ID:20300112T100000Z")
			if masterFirst {
				return rawCalendar(master, exception)
			}
			return rawCalendar(exception, master)
		}
	}
	detachedOnly := func(uid string, refused bool) string {
		if refused {
			return rawCalendar(rawTodo(uid, "CATEGORIES:"+rejectLabel, "RECURRENCE-ID:20300105T100000Z"))
		}
		return rawCalendar(rawTodo(uid, "CATEGORIES:"+rejectLabel))
	}

	cases := []struct {
		name string
		body bodyFn
	}{
		{"EXDATE", withProp("EXDATE:20300112T100000Z")},
		{"EXDATE with a parameter", withProp("EXDATE;VALUE=DATE:20300112")},
		{"empty EXDATE", withProp("EXDATE:")},
		{"RDATE", withProp("RDATE:20300119T100000Z")},
		{"empty RDATE", withProp("RDATE:")},
		{"RECURRENCE-ID", withProp("RECURRENCE-ID:20300105T100000Z")},
		{"empty RECURRENCE-ID", withProp("RECURRENCE-ID:")},
		{"EXDATE in a later VTODO", laterTodo("EXDATE:20300112T100000Z")},
		{"RDATE in a later VTODO", laterTodo("RDATE:20300119T100000Z")},
		{"detached instance only", detachedOnly},
		{"master then exception", exceptionOrder(true)},
		{"exception then master", exceptionOrder(false)},
	}

	for _, tc := range cases {
		t.Run(tc.name+" on create", func(t *testing.T) {
			e := setupTestEnv(t)
			const uid = "reject-set-new"
			path := createBase + uid + ".ics"

			rec := caldavPUT(t, e, path, tc.body(uid, true))
			require.Equal(t, http.StatusForbidden, rec.Code, "Body:\n%s", rec.Body.String())
			assert.Equal(t, unsupportedSetError, rec.Body.String())
			db.AssertMissing(t, "tasks", map[string]interface{}{"uid": uid})
			db.AssertMissing(t, "tasks", map[string]interface{}{"uid": uid + "-later"})
			db.AssertMissing(t, "labels", map[string]interface{}{"title": rejectLabel})

			// Control: the same create, without the refused property.
			rec = caldavPUT(t, e, path, tc.body(uid, false))
			require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
			assert.Equal(t, "Reject set", storedTask(t, uid).Title)
			assertIntendedMutation(t, e, path)
		})
		t.Run(tc.name+" on update", func(t *testing.T) {
			e := setupTestEnv(t)
			s := db.NewSession()
			_, err := s.ID(int64(40)).Cols("repeats").Update(&models.Task{Repeats: "FREQ=DAILY;INTERVAL=1"})
			require.NoError(t, err)
			require.NoError(t, s.Commit())
			s.Close()
			const uid = "uid-caldav-test"
			before := stateOf(t, uid)
			require.Equal(t, "FREQ=DAILY;INTERVAL=1", before.Repeats)

			rec := caldavPUT(t, e, updatePath, tc.body(uid, true))
			require.Equal(t, http.StatusForbidden, rec.Code, "Body:\n%s", rec.Body.String())
			assert.Equal(t, unsupportedSetError, rec.Body.String())
			assert.Equal(t, before, stateOf(t, uid), "a rejected update changes nothing")
			db.AssertMissing(t, "labels", map[string]interface{}{"title": rejectLabel})

			// Control: the same update, without the refused property.
			rec = caldavPUT(t, e, updatePath, tc.body(uid, false))
			require.Equal(t, http.StatusNoContent, rec.Code, "Body:\n%s", rec.Body.String())
			after := stateOf(t, uid)
			assert.Equal(t, "Reject set", after.Title)
			assert.Equal(t, 1, after.Labels)
			assert.Empty(t, after.Repeats, "an accepted PUT without RRULE removes the stored recurrence (caldav-rrule-omit)")
			assertIntendedMutation(t, e, updatePath)
			assert.Empty(t, rruleLine(getBody(t, e, updatePath)))
		})
	}

	t.Run("a collection PUT is refused the same way", func(t *testing.T) {
		e := setupTestEnv(t)
		const uid = "reject-set-collection"
		rec := caldavPUT(t, e, "/dav/projects/36", withProp("RDATE:20300119T100000Z")(uid, true))
		require.Equal(t, http.StatusForbidden, rec.Code, "Body:\n%s", rec.Body.String())
		assert.Equal(t, unsupportedSetError, rec.Body.String())
		db.AssertMissing(t, "tasks", map[string]interface{}{"uid": uid})
		rec = caldavPUT(t, e, "/dav/projects/36", withProp("")(uid, false))
		require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
		assertIntendedMutation(t, e, createBase+uid+".ics")
	})

	t.Run("RDATE inside a VTIMEZONE observance is accepted", func(t *testing.T) {
		e := setupTestEnv(t)
		const uid = "accept-zone-rdate"
		zone := "BEGIN:VTIMEZONE\r\nTZID:Test/Zone\r\n" +
			"BEGIN:STANDARD\r\nDTSTART:19701101T020000\r\nTZOFFSETFROM:-0400\r\nTZOFFSETTO:-0500\r\nRDATE:19711107T020000\r\nEND:STANDARD\r\n" +
			"END:VTIMEZONE\r\n"
		rec := caldavPUT(t, e, createBase+uid+".ics", rawCalendar(zone, rawTodo(uid, "CATEGORIES:"+rejectLabel)))
		require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
		assertIntendedMutation(t, e, createBase+uid+".ics")

		// Paired control: the same calendar with a task-level RDATE is refused and stores nothing.
		const refusedUID = "reject-zone-rdate"
		rec = caldavPUT(t, e, createBase+refusedUID+".ics", rawCalendar(zone, rawTodo(refusedUID, "CATEGORIES:"+rejectLabel, "RDATE:20300119T100000Z")))
		require.Equal(t, http.StatusForbidden, rec.Code, "Body:\n%s", rec.Body.String())
		db.AssertMissing(t, "tasks", map[string]interface{}{"uid": refusedUID})
	})
}

// createWeeklySeries creates the recurring task over HTTP through the v2 task-create route, with the
// rule as repeats_rrule, and returns its UID.
func createWeeklySeries(t *testing.T, e *echo.Echo, rule string) string {
	t.Helper()
	token, err := auth.NewUserJWTAuthtoken(&testuser15, "test-session-"+strconv.FormatInt(testuser15.ID, 10))
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"title":         "API series",
		"due_date":      "2030-01-07T10:00:00Z", // a Monday
		"repeats_rrule": rule,
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v2/projects/36/tasks", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	created := map[string]any{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	id, ok := created["id"].(float64)
	require.True(t, ok, "the v2 create response carries the task id: %v", created)
	// The v2 body does not expose the UID CalDAV addresses the task by; read it back by id.
	stored := &models.Task{}
	sess := db.NewSession()
	defer sess.Close()
	has, err := sess.ID(int64(id)).Get(stored)
	require.NoError(t, err)
	require.True(t, has)
	uid := stored.UID
	require.NotEmpty(t, uid)
	require.Equal(t, rule, zoneTaskByUID(t, uid).Repeats, "the v2 API stored the rule as sent")
	return uid
}

// An update that omits RRULE removes the stored rule (caldav-rrule-omit FR-001); a malformed one keeps
// the stored rule's selectors and limit (FR-002). Neither establishes recurrence on create. Replacing and
// clearing are asserted in TestRRuleBaselinePUTOwnsRecurrence. Risks: a client's removal by omission is
// lost; a malformed PUT silently drops selectors.
func TestPUTRecurrenceWhenOmittedOrMalformed(t *testing.T) {
	const rule = "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE,FR"
	const rendered = "RRULE:" + rule
	for name, line := range map[string]string{
		"omitted":   "",
		"malformed": "RRULE:FREQ=SOMETIMES;INTERVAL=banana",
	} {
		t.Run(name+" on update", func(t *testing.T) {
			e := setupTestEnv(t)
			uid := createWeeklySeries(t, e, rule)
			path := "/dav/projects/36/" + uid + ".ics"
			before := getBody(t, e, path)
			require.Equal(t, rendered, rruleLine(before), "the full rule renders before the PUT")

			var extra []string
			if line != "" {
				extra = append(extra, line)
			}
			rec := caldavPUT(t, e, path, rawCalendar(rawTodo(uid, extra...)))
			require.Equal(t, http.StatusNoContent, rec.Code, "Body:\n%s", rec.Body.String())
			after := getBody(t, e, path)
			if line == "" {
				assert.Empty(t, zoneTaskByUID(t, uid).Repeats, "an omitted RRULE removes the stored rule")
				assert.Empty(t, rruleLine(after), "and it is no longer rendered")
			} else {
				assert.Equal(t, rule, zoneTaskByUID(t, uid).Repeats, "a malformed RRULE keeps the stored rule")
				assert.Equal(t, rendered, rruleLine(after), "the same full rule renders after the PUT")
			}
			assert.Contains(t, after, "\nSUMMARY:Reject set\n", "the PUT itself was applied")
		})
		t.Run(name+" on create stores no recurrence", func(t *testing.T) {
			e := setupTestEnv(t)
			var extra []string
			if line != "" {
				extra = append(extra, line)
			}
			const path = "/dav/projects/36/no-recurrence.ics"
			rec := caldavPUT(t, e, path, rawCalendar(rawTodo("no-recurrence", extra...)))
			require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
			assert.Empty(t, storedTask(t, "no-recurrence").Repeats)
			assert.Empty(t, rruleLine(getBody(t, e, path)))
		})
	}
}

// A series established through the application renders, advances on status-only completions and
// stops rendering once the application clears it.
func TestStoredRecurrenceThroughCalDAV(t *testing.T) {
	e := setupTestEnv(t)
	const uid = "uid-caldav-test"
	setRule := func(rule string) {
		task := zoneTaskByUID(t, uid)
		task.RepeatsText = &rule
		s := db.NewSession()
		defer s.Close()
		require.NoError(t, task.Update(s, &testuser15))
		require.NoError(t, s.Commit())
	}
	body := func() string {
		rec := caldavGET(t, e, taskHref)
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}

	setRule("FREQ=DAILY;INTERVAL=1")
	assert.Contains(t, body(), "RRULE:FREQ=DAILY;INTERVAL=1")
	stored := storedTask(t, uid)
	first := stored.DueDate
	require.False(t, first.IsZero())

	for i := 1; i <= 2; i++ {
		rec := caldavPUT(t, e, taskHref, NewVTodo(uid, "Title Caldav Test").Status("COMPLETED").Build())
		require.Equal(t, http.StatusNoContent, rec.Code, "Body:\n%s", rec.Body.String())
		after := storedTask(t, uid)
		assert.False(t, after.Done, "completion %d reopens the series", i)
		assert.True(t, after.DueDate.After(first), "completion %d advances: %s then %s", i, first, after.DueDate)
		first = after.DueDate
		assert.Equal(t, "FREQ=DAILY;INTERVAL=1", after.Repeats)
		assert.NotContains(t, body(), "\nCOMPLETED:", "a reopened series does not render COMPLETED")
		rbReadback(t, e, taskHref, uid, "FREQ=DAILY;INTERVAL=1")
	}

	setRule("")
	assert.NotContains(t, body(), "RRULE")
	assert.Empty(t, storedTask(t, uid).Repeats)
}

// A stored rule today's creation policy rejects, which the model keeps and duplicates verbatim, still
// renders in full on GET: reading never applies the creation policy.
func TestGETRendersStoredRuleTheCreationPolicyRejects(t *testing.T) {
	e := setupTestEnv(t)
	const rule = "FREQ=HOURLY;INTERVAL=1;BYHOUR=9"
	s := db.NewSession()
	_, err := s.ID(int64(40)).Cols("repeats").Update(&models.Task{Repeats: rule})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	rec := caldavGET(t, e, taskHref)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "RRULE:"+rule)
}

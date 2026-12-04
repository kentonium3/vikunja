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
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/auth"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Mission 1 CalDAV baseline, positive half: recurrence is established through the application (the
// v2 API here) and CalDAV only renders and completes it. CalDAV neither owns nor edits the rule.
//
// Known limitations accepted for Mission 1 (kentonium3/vikunja-harness#148) and deliberately not
// tested as if fixed: DUE renders in UTC without a TZID, non-RFC v2 write shapes, COUNT with an
// off-pattern due date, sub-daily BY* rules, and the render zone being the owner's or the server's.

// rbV2 sends one authenticated v2 request as user 15 and returns the recorder.
func rbV2(t *testing.T, e *echo.Echo, method, path, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	token, err := auth.NewUserJWTAuthtoken(&testuser15, "test-session-"+strconv.FormatInt(testuser15.ID, 10))
	require.NoError(t, err)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// rbSeries is a task established through the v2 API.
type rbSeries struct {
	ID   int64
	UID  string
	Path string // the CalDAV object path
	Rule string // repeats_rrule as the v2 API answered the create
}

// rbCreateSeries creates a task over the v2 API with repeats_rrule and a due date, then reads it back
// over the v2 API. CalDAV never sets recurrence, so this is how every series here is established.
func rbCreateSeries(t *testing.T, e *echo.Echo, title string, due time.Time, rule string) rbSeries {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"title": title, "due_date": due.UTC().Format(time.RFC3339), "repeats_rrule": rule})
	require.NoError(t, err)
	rec := rbV2(t, e, http.MethodPost, "/api/v2/projects/36/tasks", "application/json", string(payload))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	created := map[string]any{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	id := int64(created["id"].(float64))
	stored, ok := created["repeats_rrule"].(string)
	require.True(t, ok, "the create response carries repeats_rrule: %v", created)

	rec = rbV2(t, e, http.MethodGet, "/api/v2/tasks/"+strconv.FormatInt(id, 10), "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	read := map[string]any{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	require.Equal(t, stored, read["repeats_rrule"], "a v2 GET shows the rule the create stored")

	s := db.NewSession()
	defer s.Close()
	task := &models.Task{}
	has, err := s.ID(id).Get(task)
	require.NoError(t, err)
	require.True(t, has)
	require.NotEmpty(t, task.UID)
	require.Equal(t, stored, task.Repeats, "the stored column is the rule the API reported")
	return rbSeries{ID: id, UID: task.UID, Path: "/dav/projects/36/" + task.UID + ".ics", Rule: stored}
}

// rbClear removes the recurrence over the v2 API the way a client does (merge patch of an empty rule).
func rbClear(t *testing.T, e *echo.Echo, s rbSeries) {
	t.Helper()
	rec := rbV2(t, e, http.MethodPatch, "/api/v2/tasks/"+strconv.FormatInt(s.ID, 10), "application/merge-patch+json", `{"repeats_rrule":""}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, rbStoredByUID(t, s.UID).Repeats, "the API clear emptied the stored rule")
}

func rbStoredByUID(t *testing.T, uid string) *models.Task {
	t.Helper()
	return storedTask(t, uid)
}

// rbUnfold joins folded content lines and normalises line endings.
func rbUnfold(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\n ", ""), "\n\t", "")
	return strings.Split(body, "\n")
}

// rbProps are the direct properties of one VTODO, by name, from unfolded content lines.
type rbProps map[string][]string

// rbVTodo selects the VTODO whose UID is uid and returns its direct properties. Nested components
// (VALARM) are skipped, folded lines are unfolded and CRLF or LF line endings both parse, so a
// property outside the target VTODO, or an alarm's, never counts.
func rbVTodo(t *testing.T, body, uid string) rbProps {
	t.Helper()
	var cur, found rbProps
	nested := 0
	for _, line := range rbUnfold(body) {
		line = strings.TrimRight(line, "\r")
		switch {
		case cur == nil && line == "BEGIN:VTODO":
			cur = rbProps{}
		case cur != nil && nested == 0 && line == "END:VTODO":
			if len(cur["UID"]) == 1 && cur["UID"][0] == uid {
				found = cur
			}
			cur = nil
		case cur != nil && strings.HasPrefix(line, "BEGIN:"):
			nested++
		case cur != nil && strings.HasPrefix(line, "END:"):
			nested--
		case cur != nil && nested == 0:
			name, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			full := name
			name, _, _ = strings.Cut(name, ";")
			cur[name] = append(cur[name], value)
			if full != name {
				// The same value, also under the name with its parameters (e.g. "RELATED-TO;RELTYPE=PARENT").
				cur[full] = append(cur[full], value)
			}
		}
	}
	require.NotNil(t, found, "no VTODO with UID %s in:\n%s", uid, body)
	return found
}

// rbAssertRule requires the VTODO with this UID to carry exactly one direct RRULE, equal to rule.
func rbAssertRule(t *testing.T, body, uid, rule string) {
	t.Helper()
	assert.Equal(t, []string{rule}, rbVTodo(t, body, uid)["RRULE"])
}

// rbAssertNoRule requires the VTODO with this UID to carry no direct RRULE.
func rbAssertNoRule(t *testing.T, body, uid string) {
	t.Helper()
	assert.Empty(t, rbVTodo(t, body, uid)["RRULE"])
}

// rbAssertSummaryDue checks the target VTODO's SUMMARY and DUE ("" for no DUE).
func rbAssertSummaryDue(t *testing.T, body, uid, summary, due string) {
	t.Helper()
	p := rbVTodo(t, body, uid)
	assert.Equal(t, []string{summary}, p["SUMMARY"])
	if due == "" {
		assert.Empty(t, p["DUE"])
	} else {
		assert.Equal(t, []string{due}, p["DUE"])
	}
}

// rbGET is a successful GET over CalDAV.
func rbGET(t *testing.T, e *echo.Echo, path string) string {
	t.Helper()
	return getBody(t, e, path)
}

// rbTimeRangeQuery is a calendar-query REPORT that returns calendar-data for the VTODOs whose range
// matches. The result is the calendar-data of each match, keyed by its href.
func rbTimeRangeQuery(t *testing.T, e *echo.Echo, start, end string) map[string]string {
	t.Helper()
	body := `<?xml version="1.0" encoding="utf-8" ?>
<C:calendar-query xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:D="DAV:">
  <D:prop><D:getetag/><C:calendar-data/></D:prop>
  <C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VTODO">
    <C:time-range start="` + start + `" end="` + end + `"/>
  </C:comp-filter></C:comp-filter></C:filter>
</C:calendar-query>`
	rec := caldavREPORT(t, e, "/dav/projects/36", body)
	require.Equal(t, http.StatusMultiStatus, rec.Code, "Body:\n%s", rec.Body.String())
	out := map[string]string{}
	for _, r := range parseMultistatus(t, rec).Responses {
		for _, ps := range r.Propstat {
			if strings.Contains(ps.Status, "200") {
				out[r.Href] = ps.Prop.CalendarData
			}
		}
	}
	return out
}

// Recurrence created through the API renders in full over CalDAV, exactly as stored, and is not
// altered by reading it.
func TestRRuleBaselineStoredRuleRendersInFull(t *testing.T) {
	due := time.Date(2030, 1, 7, 10, 0, 0, 0, time.UTC) // a Monday
	for _, tc := range []struct {
		name, input string
		// tokens the normalized rule must keep: interval, selectors and limits, not just FREQ.
		tokens []string
	}{
		{"weekly interval selectors and count", "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;COUNT=10",
			[]string{"FREQ=WEEKLY", "INTERVAL=2", "COUNT=10", "BYDAY=MO,WE"}},
		{"daily interval", "FREQ=DAILY;INTERVAL=3", []string{"FREQ=DAILY", "INTERVAL=3"}},
		{"monthly day and until", "FREQ=MONTHLY;BYMONTHDAY=15;UNTIL=20311231T000000Z",
			[]string{"FREQ=MONTHLY", "BYMONTHDAY=15", "UNTIL=20311231T000000Z"}},
		{"yearly month", "FREQ=YEARLY;INTERVAL=2;BYMONTH=3", []string{"FREQ=YEARLY", "INTERVAL=2", "BYMONTH=3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupTestEnv(t)
			s := rbCreateSeries(t, e, "Rendered series", due, tc.input)
			for _, token := range tc.tokens {
				assert.Contains(t, s.Rule, token, "the stored rule keeps %s", token)
			}

			first := rbGET(t, e, s.Path)
			rbAssertRule(t, first, s.UID, s.Rule)
			rbAssertSummaryDue(t, first, s.UID, "Rendered series", "20300107T100000Z")
			assert.Empty(t, rbVTodo(t, first, s.UID)["COMPLETED"])
			// Reading is read-only: a second GET is identical and the stored text is untouched.
			rbAssertRule(t, rbGET(t, e, s.Path), s.UID, s.Rule)
			assert.Equal(t, s.Rule, rbStoredByUID(t, s.UID).Repeats)
		})
	}

	// The weekly case pins the canonical text the serializer emits, so a renderer that dropped or
	// reordered a part is caught against a literal and not only against the stored column.
	t.Run("weekly canonical literal", func(t *testing.T) {
		e := setupTestEnv(t)
		s := rbCreateSeries(t, e, "Literal", due, "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;COUNT=10")
		assert.Equal(t, "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE", s.Rule)
		rbAssertRule(t, rbGET(t, e, s.Path), s.UID, "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE")
	})

	t.Run("an API clear removes the rule from the representation", func(t *testing.T) {
		e := setupTestEnv(t)
		s := rbCreateSeries(t, e, "Cleared", due, "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;COUNT=10")
		before := rbGET(t, e, s.Path)
		rbAssertRule(t, before, s.UID, s.Rule)
		rbAssertSummaryDue(t, before, s.UID, "Cleared", "20300107T100000Z")
		rbClear(t, e, s)
		after := rbGET(t, e, s.Path)
		rbAssertNoRule(t, after, s.UID)
		rbAssertSummaryDue(t, after, s.UID, "Cleared", "20300107T100000Z") // the same task still renders
	})

	t.Run("a nonrecurring task renders no RRULE", func(t *testing.T) {
		e := setupTestEnv(t)
		rbAssertNoRule(t, rbGET(t, e, taskHref), "uid-caldav-test")
	})
}

// A REPORT detects the stored rule: a series matches ranges after its first instance (U's superset
// rule, the series is not expanded), and a range that ends before the first instance still misses.
// The nonrecurring controls show that the lower bound is only dropped for stored recurrence.
func TestRRuleBaselineReportDetectsStoredRecurrence(t *testing.T) {
	e := setupTestEnv(t)
	series := rbCreateSeries(t, e, "Report series", time.Date(2030, 1, 7, 10, 0, 0, 0, time.UTC), "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;COUNT=10")
	later := "20300301T000000Z"
	laterEnd := "20300302T000000Z"

	t.Run("a range after the first instance matches and returns the full rule", func(t *testing.T) {
		got := rbTimeRangeQuery(t, e, later, laterEnd)
		require.Contains(t, got, series.Path)
		rbAssertRule(t, got[series.Path], series.UID, series.Rule)
		rbAssertSummaryDue(t, got[series.Path], series.UID, "Report series", "20300107T100000Z")
	})
	t.Run("a range ending before the first instance does not match", func(t *testing.T) {
		got := rbTimeRangeQuery(t, e, "20290101T000000Z", "20290102T000000Z")
		assert.NotContains(t, got, series.Path)
	})
	t.Run("a range around the first instance matches", func(t *testing.T) {
		got := rbTimeRangeQuery(t, e, "20300107T000000Z", "20300108T000000Z")
		assert.Contains(t, got, series.Path)
	})

	// The same task without its stored rule no longer matches the late range: the match came from
	// the stored recurrence and nothing else.
	t.Run("clearing the stored rule restores the lower bound", func(t *testing.T) {
		rbClear(t, e, series)
		assert.NotContains(t, rbTimeRangeQuery(t, e, later, laterEnd), series.Path)
		// The same VTODO, returned by an in-range REPORT after the clear, carries no RRULE.
		got := rbTimeRangeQuery(t, e, "20300107T000000Z", "20300108T000000Z")
		require.Contains(t, got, series.Path)
		rbAssertNoRule(t, got[series.Path], series.UID)
		rbAssertSummaryDue(t, got[series.Path], series.UID, "Report series", "20300107T100000Z")
	})

	// Nonrecurring VTODO date combinations (RFC 4791 §9.9 as U implements it), each with a matching
	// and a non-matching range, so a filter that ignored the range would fail one of the pair.
	t.Run("nonrecurring date combinations", func(t *testing.T) {
		mk := func(uid string, b *VTodoBuilder) string {
			path := "/dav/projects/36/" + uid + ".ics"
			rec := caldavPUT(t, e, path, b.Build())
			require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
			return path
		}
		d := func(day, hour int) time.Time { return time.Date(2031, 6, day, hour, 0, 0, 0, time.UTC) }
		dueOnly := mk("rb-due-only", NewVTodo("rb-due-only", "due only").Due(d(10, 10)))
		startDue := mk("rb-start-due", NewVTodo("rb-start-due", "start and due").DtStart(d(8, 10)).Due(d(10, 10)))
		startOnly := mk("rb-start-only", NewVTodo("rb-start-only", "start only").DtStart(d(15, 10)))

		for _, tc := range []struct {
			name       string
			start, end string
			match      []string
			miss       []string
		}{
			{"range around the due date", "20310609T000000Z", "20310611T000000Z", []string{dueOnly, startDue}, []string{startOnly}},
			{"range before everything", "20310601T000000Z", "20310605T000000Z", nil, []string{dueOnly, startDue, startOnly}},
			{"range after everything", "20310701T000000Z", "20310705T000000Z", nil, []string{dueOnly, startDue, startOnly}},
			{"range between start and due", "20310809T000000Z", "20310809T120000Z", nil, []string{dueOnly, startDue, startOnly}},
			{"range containing only the start", "20310615T000000Z", "20310616T000000Z", []string{startOnly}, []string{dueOnly, startDue}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := rbTimeRangeQuery(t, e, tc.start, tc.end)
				for _, p := range tc.match {
					assert.Contains(t, got, p)
				}
				for _, p := range tc.miss {
					assert.NotContains(t, got, p)
				}
			})
		}
		// The start+due pair matches between its own start and due.
		assert.Contains(t, rbTimeRangeQuery(t, e, "20310609T000000Z", "20310609T120000Z"), startDue)

		// DTSTART with DURATION (stored as an end after the start), CREATED alone, and CREATED with
		// COMPLETED: each has a matching and a non-matching range.
		startDur := mk("rb-start-duration", NewVTodo("rb-start-duration", "start and duration").DtStart(d(20, 10)).Duration("PT48H"))
		created := mk("rb-created-only", NewVTodo("rb-created-only", "created only"))
		doneBody := mk("rb-created-completed", NewVTodo("rb-created-completed", "created and completed"))
		// Creation and completion are the server's clock, so pin both: created 2031-06-01, completed 2031-06-10.
		require.Equal(t, http.StatusNoContent, caldavPUT(t, e, doneBody,
			NewVTodo("rb-created-completed", "created and completed").Status("COMPLETED").Completed(d(10, 0)).Build()).Code)
		for uid, set := range map[string]*models.Task{
			"rb-created-only":      {Created: d(1, 0)},
			"rb-created-completed": {Created: d(1, 0), DoneAt: d(10, 0)},
		} {
			sess := db.NewSession()
			cols := []string{"created"}
			if !set.DoneAt.IsZero() {
				cols = append(cols, "done_at")
			}
			_, err := sess.Where("uid = ?", uid).Cols(cols...).NoAutoTime().Update(set)
			require.NoError(t, err)
			require.NoError(t, sess.Commit())
			sess.Close()
		}
		doneProps := rbVTodo(t, rbGET(t, e, doneBody), "rb-created-completed")
		assert.Equal(t, []string{"20310610T000000Z"}, doneProps["COMPLETED"])
		assert.Equal(t, []string{"20310601T000000Z"}, doneProps["CREATED"])
		assert.Empty(t, rbVTodo(t, rbGET(t, e, created), "rb-created-only")["COMPLETED"])

		for _, tc := range []struct {
			name       string
			start, end string
			match      []string
			miss       []string
		}{
			{"duration: inside the span", "20310621T000000Z", "20310621T120000Z", []string{startDur}, nil},
			{"duration: after the span", "20310625T000000Z", "20310626T000000Z", nil, []string{startDur}},
			{"duration: before the start", "20310618T000000Z", "20310619T000000Z", nil, []string{startDur}},
			{"created: a range ending after creation", "20310501T000000Z", "20310630T000000Z", []string{created, doneBody}, nil},
			{"created: a range ending before creation", "20310401T000000Z", "20310510T000000Z", nil, []string{created, doneBody}},
			{"completed: strictly between creation and completion", "20310604T000000Z", "20310606T000000Z", []string{created, doneBody}, nil},
			{"completed: a range after both dates", "20310612T000000Z", "20310614T000000Z", []string{created}, []string{doneBody}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := rbTimeRangeQuery(t, e, tc.start, tc.end)
				for _, p := range tc.match {
					assert.Contains(t, got, p)
				}
				for _, p := range tc.miss {
					assert.NotContains(t, got, p)
				}
			})
		}
	})
}

// The server owns recurrence for a PUT, on both the object and the collection route, for existing and
// for new tasks: whatever RRULE the body carries, the PUT neither edits nor establishes recurrence,
// while the rest of the replacement applies. The existing-task rows double as FR-008's positive
// control: the API-created series renders its full stored rule before and after.
func TestRRuleBaselinePUTDoesNotOwnRecurrence(t *testing.T) {
	inputs := []struct{ id, line string }{
		{"omitted", ""},
		{"valid", "RRULE:FREQ=DAILY;INTERVAL=1;COUNT=3"},
		{"empty", "RRULE:"},
		{"malformed", "RRULE:FREQ=SOMETIMES;INTERVAL=banana"},
	}
	routes := []string{"object", "collection"}
	due := time.Date(2030, 1, 7, 10, 0, 0, 0, time.UTC)

	for _, in := range inputs {
		for _, route := range routes {
			body := func(uid, title string) string {
				lines := []string{"DESCRIPTION:changed by " + in.id, "PRIORITY:2"}
				if in.line != "" {
					lines = append(lines, in.line)
				}
				todo := strings.Replace(rawTodo(uid, lines...), "SUMMARY:Reject set", "SUMMARY:"+title, 1)
				return rawCalendar(todo)
			}
			pathFor := func(uid string) string {
				if route == "collection" {
					return "/dav/projects/36"
				}
				return "/dav/projects/36/" + uid + ".ics"
			}

			t.Run(in.id+" on an existing task via the "+route+" route", func(t *testing.T) {
				e := setupTestEnv(t)
				s := rbCreateSeries(t, e, "API series", due, "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE,FR")
				before := rbGET(t, e, s.Path)
				rbAssertRule(t, before, s.UID, s.Rule)

				rec := caldavPUT(t, e, pathFor(s.UID), body(s.UID, "Changed "+in.id))
				require.Equal(t, http.StatusNoContent, rec.Code, "Body:\n%s", rec.Body.String())

				stored := rbStoredByUID(t, s.UID)
				assert.Equal(t, s.Rule, stored.Repeats, "the stored rule is untouched")
				after := rbGET(t, e, s.Path)
				rbAssertRule(t, after, s.UID, s.Rule)
				rbAssertSummaryDue(t, after, s.UID, "Changed "+in.id, "20300105T100000Z") // the PUT itself replaced the summary and due
				assert.Equal(t, []string{"changed by " + in.id}, rbVTodo(t, after, s.UID)["DESCRIPTION"], "and the description")
				assert.Equal(t, int64(4), stored.Priority, "and the priority (VTODO PRIORITY:2 is Vikunja 4)")
			})

			t.Run(in.id+" on a fresh UID via the "+route+" route", func(t *testing.T) {
				e := setupTestEnv(t)
				const uid = "rb-fresh-uid"
				rec := caldavPUT(t, e, pathFor(uid), body(uid, "Fresh "+in.id))
				require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
				assert.Empty(t, rbStoredByUID(t, uid).Repeats, "no recurrence is established")
				got := rbGET(t, e, "/dav/projects/36/"+uid+".ics")
				rbAssertSummaryDue(t, got, uid, "Fresh "+in.id, "20300105T100000Z")
				rbAssertNoRule(t, got, uid)
			})
		}
	}
}

const rbICalTime = "20060102T150405Z"

// rbComplete is a status-only completion as a client sends it: the DUE it last read over CalDAV, with
// STATUS:COMPLETED and no RRULE. The due date comes from the representation, not the database, so a
// stale rendering cannot hide behind the stored value.
func rbComplete(t *testing.T, e *echo.Echo, s rbSeries, title string, extra func(*VTodoBuilder)) {
	t.Helper()
	dues := rbVTodo(t, rbGET(t, e, s.Path), s.UID)["DUE"]
	require.Len(t, dues, 1)
	due, err := time.Parse(rbICalTime, dues[0])
	require.NoError(t, err)
	b := NewVTodo(s.UID, title).Due(due).Status("COMPLETED")
	if extra != nil {
		extra(b)
	}
	rec := caldavPUT(t, e, s.Path, b.Build())
	require.Equal(t, http.StatusNoContent, rec.Code, "Body:\n%s", rec.Body.String())
}

func rbUTC(m time.Month, d, h, mi int) time.Time {
	return time.Date(2030, m, d, h, mi, 0, 0, time.UTC)
}

// rbAssertReopened checks a reopened series through the database and the representation: not done,
// exactly this due date and exactly this remaining rule in the VTODO, and no COMPLETED or STATUS.
func rbAssertReopened(t *testing.T, e *echo.Echo, s rbSeries, due time.Time, rule string) {
	t.Helper()
	task := rbStoredByUID(t, s.UID)
	assert.False(t, task.Done, "reopened")
	assert.Equal(t, due, task.DueDate.UTC())
	assert.Equal(t, rule, task.Repeats)
	p := rbVTodo(t, rbGET(t, e, s.Path), s.UID)
	assert.Equal(t, []string{due.Format(rbICalTime)}, p["DUE"], "the representation shows the advanced due date")
	assert.Equal(t, []string{rule}, p["RRULE"], "and the exact remaining rule")
	assert.Empty(t, p["COMPLETED"], "a reopened task renders no COMPLETED")
	assert.NotEqual(t, []string{"COMPLETED"}, p["STATUS"])
}

// Two successive status-only completions advance an unexhausted series and reopen it each time.
func TestRRuleBaselineTwoCompletionsAdvanceAndReopen(t *testing.T) {
	e := setupTestEnv(t)
	// Mon/Wed every second week from Monday 2030-01-07: Mon 7, Wed 9, Mon 21.
	s := rbCreateSeries(t, e, "Two completions", rbUTC(1, 7, 9, 0), "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;COUNT=8")
	require.Equal(t, "FREQ=WEEKLY;INTERVAL=2;COUNT=8;BYDAY=MO,WE", s.Rule)

	rbComplete(t, e, s, "Two completions", nil)
	rbAssertReopened(t, e, s, rbUTC(1, 9, 9, 0), "FREQ=WEEKLY;INTERVAL=2;COUNT=7;BYDAY=MO,WE")
	rbComplete(t, e, s, "Two completions", nil)
	rbAssertReopened(t, e, s, rbUTC(1, 21, 9, 0), "FREQ=WEEKLY;INTERVAL=2;COUNT=6;BYDAY=MO,WE")
}

// Exhaustion has distinct inherited outcomes: a spent COUNT clears the stored rule, an UNTIL that
// passes keeps it. Either way the last completion is final and the due date does not move.
func TestRRuleBaselineCompletionExhaustion(t *testing.T) {
	for _, tc := range []struct {
		name, rule   string
		due          time.Time
		wantDueAfter []time.Time // each completion that still advances the series
		ruleAtEnd    string      // "" means the rule is cleared
	}{
		{"COUNT of one clears the rule", "FREQ=DAILY;INTERVAL=1;COUNT=1", rbUTC(1, 7, 10, 0), nil, ""},
		{"UNTIL before the next occurrence keeps the rule", "FREQ=DAILY;INTERVAL=1;UNTIL=20300107T100000Z", rbUTC(1, 7, 10, 0), nil,
			"FREQ=DAILY;INTERVAL=1;UNTIL=20300107T100000Z"},
		{"UNTIL allows one more occurrence, then keeps the rule", "FREQ=DAILY;INTERVAL=1;UNTIL=20300108T100000Z", rbUTC(1, 7, 10, 0),
			[]time.Time{rbUTC(1, 8, 10, 0)}, "FREQ=DAILY;INTERVAL=1;UNTIL=20300108T100000Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupTestEnv(t)
			s := rbCreateSeries(t, e, "Limited", tc.due, tc.rule)
			require.Equal(t, tc.rule, s.Rule)
			last := tc.due
			for _, want := range tc.wantDueAfter {
				rbComplete(t, e, s, "Limited", nil)
				rbAssertReopened(t, e, s, want, tc.rule)
				last = want
			}
			rbComplete(t, e, s, "Limited", nil)
			ended := rbStoredByUID(t, s.UID)
			assert.True(t, ended.Done, "the exhausted series stays completed")
			assert.Equal(t, last, ended.DueDate.UTC(), "the final completion does not move the due date")
			assert.Equal(t, tc.ruleAtEnd, ended.Repeats)
			p := rbVTodo(t, rbGET(t, e, s.Path), s.UID)
			assert.Equal(t, []string{"COMPLETED"}, p["STATUS"])
			assert.NotEmpty(t, p["COMPLETED"])
			assert.Equal(t, []string{last.Format(rbICalTime)}, p["DUE"])
			if tc.ruleAtEnd == "" {
				assert.Empty(t, p["RRULE"])
			} else {
				assert.Equal(t, []string{tc.ruleAtEnd}, p["RRULE"])
			}
		})
	}

	t.Run("a nonrecurring task completes and a later PUT reopens it", func(t *testing.T) {
		e := setupTestEnv(t)
		const uid = "rb-plain"
		path := "/dav/projects/36/" + uid + ".ics"
		due := rbUTC(1, 7, 10, 0)
		require.Equal(t, http.StatusCreated, caldavPUT(t, e, path, NewVTodo(uid, "Plain").Due(due).Build()).Code)
		require.Equal(t, http.StatusNoContent, caldavPUT(t, e, path, NewVTodo(uid, "Plain").Due(due).Status("COMPLETED").Build()).Code)
		done := rbStoredByUID(t, uid)
		assert.True(t, done.Done)
		assert.Equal(t, due, done.DueDate.UTC(), "a nonrecurring task keeps its due date")
		assert.NotEmpty(t, rbVTodo(t, rbGET(t, e, path), uid)["COMPLETED"])
		require.Equal(t, http.StatusNoContent, caldavPUT(t, e, path, NewVTodo(uid, "Plain").Due(due).Status("NEEDS-ACTION").Build()).Code)
		assert.False(t, rbStoredByUID(t, uid).Done, "reopened")
		assert.Empty(t, rbVTodo(t, rbGET(t, e, path), uid)["COMPLETED"])
	})
}

// An absolute reminder keeps its offset to the due date through a completion.
func TestRRuleBaselineCompletionMovesReminder(t *testing.T) {
	e := setupTestEnv(t)
	due := rbUTC(1, 7, 9, 0)
	s := rbCreateSeries(t, e, "With reminder", due, "FREQ=DAILY;INTERVAL=1")
	remindAt := due.Add(-time.Hour)
	rbSetAbsoluteReminder(t, s.UID, remindAt)

	rbComplete(t, e, s, "With reminder", func(b *VTodoBuilder) { b.AlarmAbsolute(remindAt) })
	task := rbStoredByUID(t, s.UID)
	assert.False(t, task.Done)
	assert.Equal(t, rbUTC(1, 8, 9, 0), task.DueDate.UTC())
	require.Len(t, task.Reminders, 1)
	assert.Equal(t, rbUTC(1, 8, 8, 0), task.Reminders[0].Reminder.UTC(), "the reminder moves with the due date")
}

func rbSetAbsoluteReminder(t *testing.T, uid string, at time.Time) {
	t.Helper()
	task := zoneTaskByUID(t, uid)
	task.Reminders = []*models.TaskReminder{{Reminder: at}}
	s := db.NewSession()
	defer s.Close()
	require.NoError(t, task.Update(s, &testuser15))
	require.NoError(t, s.Commit())
	require.Len(t, rbStoredByUID(t, uid).Reminders, 1)
}

// The inherited timezone and DST cases, set up through the API and completed over CalDAV. They do not
// depend on PUT carrying an RRULE.
func TestRRuleBaselineTimezoneCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, zone, server, rule string
		due, want                time.Time
	}{
		{"weekly in New York", "America/New_York", "GMT", "FREQ=WEEKLY;BYDAY=MO,WE,FR", rbUTC(10, 29, 0, 0), rbUTC(10, 31, 0, 0)},
		{"weekly with an empty owner zone uses the server zone", "", "GMT", "FREQ=WEEKLY;BYDAY=MO,WE,FR", rbUTC(10, 29, 0, 0), rbUTC(10, 30, 0, 0)},
		{"daily 02:30 skips the DST gap", "America/New_York", "GMT", "FREQ=DAILY;INTERVAL=1", rbUTC(3, 9, 7, 30), rbUTC(3, 11, 6, 30)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupTestEnv(t)
			config.ServiceTimeZone.Set(tc.server)
			zoneSetCaldavUser(t, tc.zone)
			s := rbCreateSeries(t, e, "Zone "+tc.name, tc.due, tc.rule)
			rbAssertRule(t, rbGET(t, e, s.Path), s.UID, s.Rule)

			rbComplete(t, e, s, "Zone "+tc.name, nil)
			rbAssertReopened(t, e, s, tc.want, s.Rule)
		})
	}

	// Pinned current behaviour, not a guarantee (kentonium3/vikunja-harness#148): DUE renders in UTC
	// with no TZID, so a client in the owner's zone sees the instant but not the zone's wall time.
	t.Run("DUE renders in UTC without a TZID (known limitation, harness#148)", func(t *testing.T) {
		e := setupTestEnv(t)
		zoneSetCaldavUser(t, "America/New_York")
		s := rbCreateSeries(t, e, "Pinned", rbUTC(10, 29, 0, 0), "FREQ=WEEKLY;BYDAY=MO,WE,FR")
		body := rbGET(t, e, s.Path)
		assert.Equal(t, []string{"20301029T000000Z"}, rbVTodo(t, body, s.UID)["DUE"])
		assert.NotContains(t, body, "DUE;TZID")
	})
}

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
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	ics "github.com/arran4/golang-ical"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm/contexts"
)

func TestWP06PersistedDependencies(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/uid-caldav-test.ics"
	firstAlarm := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	seed := NewVTodo("uid-caldav-test", "dependency fixture").
		Categories("dependency alpha", "dependency beta").
		AlarmAbsolute(firstAlarm).AlarmAbsolute(firstAlarm.Add(time.Hour)).
		RelatedToParent("uid-caldav-test-parent-task").
		RelatedToChild("uid-caldav-test-child-task").Build()
	require.Equal(t, http.StatusCreated, caldavPUT(t, e, path, seed).Code)
	s := db.NewSession()
	var task models.Task
	found, err := s.ID(40).Get(&task)
	require.NoError(t, err)
	require.True(t, found)
	var label models.Label
	found, err = s.Where("title = ?", "dependency alpha").Get(&label)
	require.NoError(t, err)
	require.True(t, found)
	var reminders []models.TaskReminder
	require.NoError(t, s.Where("task_id = ?", task.ID).OrderBy("id").Find(&reminders))
	require.Len(t, reminders, 2)
	require.NoError(t, s.Close())
	get := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, get.Code)
	require.Contains(t, get.Body.String(), "dependency alpha")
	require.Contains(t, get.Body.String(), "dependency beta")
	require.Equal(t, 2, strings.Count(get.Body.String(), "BEGIN:VALARM"))
	require.Equal(t, 2, strings.Count(get.Body.String(), "RELATED-TO;"))
	checkStable := func() {
		t.Helper()
		require.Equal(t, strongResourceTag(get.Body.String()), get.Header().Get("ETag"))
		for i := 0; i < 100; i++ {
			again := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, again.Code)
			require.Equal(t, get.Body.String(), again.Body.String())
			require.Equal(t, get.Header().Get("ETag"), again.Header().Get("ETag"))
		}
	}
	checkStable()
	for _, change := range []struct {
		name, table, property string
		id                    int64
		values                map[string]interface{}
	}{
		{"label", "labels", "dependency renamed", label.ID, map[string]interface{}{"title": "dependency renamed"}},
		{"reminder", "task_reminders", "TRIGGER;VALUE=DATE-TIME:20300104T030405Z", reminders[0].ID, map[string]interface{}{"reminder": firstAlarm.Add(48 * time.Hour)}},
		{"relation endpoint", "tasks", "RELATED-TO;RELTYPE=PARENT:dependency-renamed-parent", 41, map[string]interface{}{"uid": "dependency-renamed-parent"}},
	} {
		t.Run(change.name, func(t *testing.T) {
			s := db.NewSession()
			rows, err := s.Table(change.table).Where("id = ?", change.id).Update(change.values)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			after := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, after.Code)
			require.Contains(t, after.Body.String(), change.property)
			require.NotEqual(t, get.Body.String(), after.Body.String())
			require.NotEqual(t, get.Header().Get("ETag"), after.Header().Get("ETag"))
			s = db.NewSession()
			var persisted models.Task
			found, err := s.ID(task.ID).Get(&persisted)
			require.NoError(t, err)
			require.True(t, found)
			require.True(t, task.Updated.Equal(persisted.Updated), "dependency edit must leave target timestamp fixed")
			require.NoError(t, s.Close())
			get = after
			checkStable()
		})
	}
}

func TestReportCalendarQuery(t *testing.T) {
	// RFC 4791 §7.8 (rfc4791.txt line 1967):
	// "The CALDAV:calendar-query REPORT performs a search for all calendar
	//  object resources that match a specified filter."

	t.Run("calendar-query returns 207 Multi-Status", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)

		assertResponseStatus(t, rec, 207)
	})

	t.Run("calendar-query returns all tasks in project", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)

		assertResponseStatus(t, rec, 207)
		ms := parseMultistatus(t, rec)

		// Project 36 has 5 tasks in fixtures (40, 41, 42, 43, 45)
		assert.Len(t, ms.Responses, 5,
			"Should return all 5 tasks from project 36")
	})

	t.Run("calendar-query responses include ETag", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)

		ms := parseMultistatus(t, rec)
		for _, r := range ms.Responses {
			prop := getSuccessfulProp(t, r)
			assert.NotEmpty(t, prop.GetETag,
				"Each response should include an ETag. Href: %s", r.Href)
		}
	})

	t.Run("calendar-query responses include valid calendar-data", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)

		ms := parseMultistatus(t, rec)
		for i, r := range ms.Responses {
			prop := getSuccessfulProp(t, r)
			assert.NotEmpty(t, prop.CalendarData,
				"Response %d should include calendar-data. Href: %s", i, r.Href)

			// Each calendar-data should be parseable iCalendar
			cal := parseICalFromString(t, prop.CalendarData)
			vtodo := getVTodo(t, cal)

			uid := getVTodoProperty(vtodo, ics.ComponentPropertyUniqueId)
			assert.NotEmpty(t, uid, "VTODO %d should have a UID", i)

			summary := getVTodoProperty(vtodo, ics.ComponentPropertySummary)
			assert.NotEmpty(t, summary, "VTODO %d should have a SUMMARY", i)
		}
	})

	t.Run("calendar-query response hrefs point to correct resources", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)

		ms := parseMultistatus(t, rec)
		for _, r := range ms.Responses {
			// Each href should be a valid task URL containing the project ID and .ics
			assert.Contains(t, r.Href, "/dav/projects/",
				"Href should contain /dav/projects/")
			assert.True(t, strings.HasSuffix(r.Href, ".ics"),
				"Href should end with .ics. Got: %s", r.Href)
		}
	})

	t.Run("calendar-query on nonexistent project returns error", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/99999", ReportCalendarQuery)

		// Should be 404 or similar error, not 200/207
		assert.NotEqual(t, 207, rec.Code,
			"REPORT on nonexistent project should not return 207")
	})

	t.Run("calendar-query on project 38 returns correct task count", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavREPORT(t, e, "/dav/projects/38", ReportCalendarQuery)

		assertResponseStatus(t, rec, 207)
		ms := parseMultistatus(t, rec)
		// Project 38 has 2 tasks (44, 46)
		assert.Len(t, ms.Responses, 2,
			"Project 38 should have 2 tasks")
	})

	// Percent signs used to be corrupted with Go fmt verb artifacts like
	// %!s(MISSING), but only in REPORT responses (#3230).
	t.Run("calendar-query preserves percent signs in task data", func(t *testing.T) {
		e := setupTestEnv(t)

		vtodo := NewVTodo("percent-uid", "Test %s and %d verbs, 100% done").Build()
		rec := caldavPUT(t, e, "/dav/projects/36/percent-uid.ics", vtodo)
		assertResponseStatus(t, rec, 201)

		rec = caldavREPORT(t, e, "/dav/projects/36", ReportCalendarQuery)
		assertResponseStatus(t, rec, 207)

		body := rec.Body.String()
		assert.Contains(t, body, `Test %s and %d verbs\, 100% done`)
		assert.NotContains(t, body, "(MISSING)")
		assert.NotContains(t, body, "(NOVERB)")
	})
}

const reportInitialSync = `<D:sync-collection xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:sync-token/><D:sync-level>1</D:sync-level><D:prop><D:getetag/><C:calendar-data/></D:prop></D:sync-collection>`

// Check the same actor and URL, including the collection wrapper, through each
// response path. A listing must resolve the canonical candidate before filtering.
func assertReportResourceIdentity(t *testing.T, e *echo.Echo, collection, path, summary string) {
	t.Helper()
	get := caldavGET(t, e, path)
	require.Equal(t, 200, get.Code, get.Body.String())
	require.Contains(t, get.Body.String(), "SUMMARY:"+summary)
	require.Contains(t, get.Body.String(), "X-WR-CALNAME:")
	tag := strongResourceTag(get.Body.String())
	assert.Equal(t, tag, get.Header().Get("ETag"))
	for _, request := range []struct {
		name, method, path, body, depth string
		data                            bool
	}{
		{"task-propfind", "PROPFIND", path, PropfindResourceProperties, "0", false},
		{"listing", "PROPFIND", collection, PropfindResourceProperties, "1", false},
		{"query", "REPORT", collection, ReportCalendarQuery, "1", true},
		{"multiget", "REPORT", collection, ReportCalendarMultiget(path, path), "1", true},
		{"sync", "REPORT", collection, reportInitialSync, "1", true},
	} {
		t.Run(request.name, func(t *testing.T) {
			rec := caldavRequest(t, e, request.method, request.path, request.body, map[string]string{"Depth": request.depth})
			require.Equal(t, 207, rec.Code, rec.Body.String())
			found := 0
			for _, response := range parseMultistatus(t, rec).Responses {
				if response.Href != path {
					continue
				}
				found++
				prop := getSuccessfulProp(t, response)
				assert.Equal(t, tag, prop.GetETag)
				if request.data {
					assert.Equal(t, get.Body.String(), prop.CalendarData)
				}
			}
			assert.Equal(t, 1, found, "exactly one eligible resource per href")
		})
	}
}

func TestReportDuplicateResourceIdentity(t *testing.T) {
	for _, kind := range []string{"real", "favorites", "saved-filter"} {
		t.Run(kind, func(t *testing.T) {
			e := setupTestEnv(t)
			id := int64(36)
			s := db.NewSession()
			defer s.Close()
			if kind == "favorites" {
				id = models.FavoritesPseudoProjectID
			}
			if kind == "saved-filter" {
				filter := &models.SavedFilter{Title: "identity & wrapper", Filters: &models.TaskCollection{Filter: "done = false"}}
				require.NoError(t, filter.Create(s, &testuser15))
				id = -filter.ID - 1
			}
			// An older foreign candidate must never become the selected resource.
			foreign := &models.Task{ProjectID: 1, UID: "report-duplicate", Title: "foreign candidate", IsFavorite: true}
			require.NoError(t, foreign.Create(s, &testuser1))
			low := &models.Task{ProjectID: 36, UID: foreign.UID, Title: "lowest eligible", IsFavorite: true}
			high := &models.Task{ProjectID: 36, UID: foreign.UID, Title: "higher eligible", IsFavorite: true}
			require.NoError(t, low.Create(s, &testuser15))
			require.NoError(t, high.Create(s, &testuser15))
			require.NoError(t, s.Commit())
			collection := fmt.Sprintf("/dav/projects/%d/", id)
			path := collection + low.UID + ".ics"
			t.Run("lowest", func(t *testing.T) {
				assertReportResourceIdentity(t, e, collection, path, low.Title)
			})
			// Make the lowest candidate ineligible through the existing model writer.
			update := db.NewSession()
			defer update.Close()
			require.NoError(t, low.ReadOne(update, &testuser15))
			switch kind {
			case "real":
				low.ProjectID = 38
			case "favorites":
				low.IsFavorite = false
			case "saved-filter":
				low.Done = true
			}
			require.NoError(t, low.Update(update, &testuser15))
			require.NoError(t, update.Commit())
			t.Run("reselected", func(t *testing.T) {
				assertReportResourceIdentity(t, e, collection, path, high.Title)
			})
		})
	}
}

func TestReportFilteredResourceTag(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/report-filter-unique.ics"
	put := caldavPUT(t, e, path, NewVTodo("report-filter-unique", "Filtered target").Build())
	require.Equal(t, 201, put.Code)
	get := caldavGET(t, e, path)
	require.Equal(t, 200, get.Code)
	// Filtering the resource set must retain the complete resource's bytes/tag.
	// The pinned dependency does not implement calendar-data property projection.
	body := strings.Replace(ReportCalendarQuery, `<C:comp-filter name="VTODO"/>`, `<C:comp-filter name="VTODO"><C:prop-filter name="UID"><C:text-match collation="i;octet">report-filter-unique</C:text-match></C:prop-filter></C:comp-filter>`, 1)
	rec := caldavREPORT(t, e, "/dav/projects/36/", body)
	require.Equal(t, 207, rec.Code, rec.Body.String())
	ms := parseMultistatus(t, rec)
	require.Len(t, ms.Responses, 1)
	prop := getSuccessfulProp(t, ms.Responses[0])
	assert.Equal(t, path, ms.Responses[0].Href)
	assert.Equal(t, strongResourceTag(get.Body.String()), prop.GetETag)
	assert.Equal(t, get.Body.String(), prop.CalendarData)
	// Same fixture, negative control: a valid filter with no match is empty.
	missing := strings.ReplaceAll(body, "report-filter-unique", "report-filter-absent")
	noMatch := caldavREPORT(t, e, "/dav/projects/36/", missing)
	require.Equal(t, 207, noMatch.Code)
	assert.Empty(t, parseMultistatus(t, noMatch).Responses)
}

type reportMeasurementHook struct {
	active  atomic.Bool
	queries atomic.Int64
}

func (h *reportMeasurementHook) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if h.active.Load() {
		h.queries.Add(1)
	}
	return c.Ctx, nil
}

func (*reportMeasurementHook) AfterProcess(*contexts.ContextHook) error { return nil }

func TestReportBulkMeasurement(t *testing.T) {
	// Observations, not timing thresholds. Count all SQL statements issued by the
	// complete authenticated REPORT, excluding fixture creation and XML decoding.
	for _, added := range []int{0, 20, 95} {
		t.Run(fmt.Sprintf("resources-%d", added+5), func(t *testing.T) {
			e := setupTestEnv(t)
			s := db.NewSession()
			for i := 0; i < added; i++ {
				task := &models.Task{ProjectID: 36, UID: fmt.Sprintf("bulk-%d", i), Title: fmt.Sprintf("Bulk task %d", i)}
				require.NoError(t, task.Create(s, &testuser15))
			}
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			engine, err := db.CreateTestEngine()
			require.NoError(t, err)
			hook := &reportMeasurementHook{}
			engine.AddHook(hook)
			t.Cleanup(func() { hook.active.Store(false) })
			for sample := 1; sample <= 3; sample++ {
				hook.queries.Store(0)
				hook.active.Store(true)
				start := time.Now()
				rec := caldavREPORT(t, e, "/dav/projects/36/", ReportCalendarQuery)
				elapsed := time.Since(start)
				hook.active.Store(false)
				require.Equal(t, 207, rec.Code, rec.Body.String())
				ms := parseMultistatus(t, rec)
				require.Len(t, ms.Responses, added+5)
				t.Logf("bulk REPORT resources=%d sample=%d sql_statements=%d latency=%s response_bytes=%d", len(ms.Responses), sample, hook.queries.Load(), elapsed, rec.Body.Len())
			}
		})
	}
}

func TestReportCalendarMultiget(t *testing.T) {
	// RFC 4791 §7.9 (rfc4791.txt line 3479):
	// "The CALDAV:calendar-multiget REPORT is used to retrieve specific
	//  calendar object resources from within a collection."

	t.Run("calendar-multiget returns requested tasks", func(t *testing.T) {
		e := setupTestEnv(t)

		// Request two specific tasks from project 36
		body := ReportCalendarMultiget(
			"/dav/projects/36/uid-caldav-test.ics",
			"/dav/projects/36/uid-caldav-test-parent-task.ics",
		)

		rec := caldavREPORT(t, e, "/dav/projects/36", body)

		assertResponseStatus(t, rec, 207)
		ms := parseMultistatus(t, rec)

		assert.Len(t, ms.Responses, 2,
			"Should return exactly the 2 requested tasks")
	})

	t.Run("calendar-multiget returns calendar-data for each task", func(t *testing.T) {
		e := setupTestEnv(t)

		body := ReportCalendarMultiget(
			"/dav/projects/36/uid-caldav-test.ics",
		)

		rec := caldavREPORT(t, e, "/dav/projects/36", body)

		assertResponseStatus(t, rec, 207)
		ms := parseMultistatus(t, rec)
		require.Len(t, ms.Responses, 1)

		prop := getSuccessfulProp(t, ms.Responses[0])
		assert.NotEmpty(t, prop.CalendarData, "Should include calendar-data")
		assert.NotEmpty(t, prop.GetETag, "Should include ETag")

		// Verify the returned data matches the requested task
		cal := parseICalFromString(t, prop.CalendarData)
		vtodo := getVTodo(t, cal)
		assert.Equal(t, "uid-caldav-test", getVTodoProperty(vtodo, ics.ComponentPropertyUniqueId))
	})

	t.Run("calendar-multiget with nonexistent href returns 404 for that href", func(t *testing.T) {
		e := setupTestEnv(t)

		body := ReportCalendarMultiget(
			"/dav/projects/36/uid-caldav-test.ics",
			"/dav/projects/36/nonexistent-uid.ics",
		)

		rec := caldavREPORT(t, e, "/dav/projects/36", body)

		assertResponseStatus(t, rec, 207)
		ms := parseMultistatus(t, rec)

		// Should still return results — the existing task should be there
		// The nonexistent one might be absent or have a 404 propstat
		foundExisting := false
		for _, r := range ms.Responses {
			if strings.Contains(r.Href, "uid-caldav-test") {
				foundExisting = true
				prop := getSuccessfulProp(t, r)
				assert.NotEmpty(t, prop.CalendarData)
			}
		}
		assert.True(t, foundExisting,
			"Should still return the existing task even when one href is invalid")
	})

	t.Run("calendar-multiget with empty href list returns empty", func(t *testing.T) {
		e := setupTestEnv(t)

		body := ReportCalendarMultiget() // No hrefs

		rec := caldavREPORT(t, e, "/dav/projects/36", body)

		// Should return 207 with no responses, or possibly an error
		assert.True(t, rec.Code == 207 || rec.Code >= 400,
			"Empty multiget should return 207 (empty) or an error, got %d", rec.Code)
	})

	t.Run("calendar-multiget ETags match PROPFIND ETags", func(t *testing.T) {
		e := setupTestEnv(t)

		// Get ETag via PROPFIND
		propfindRec := caldavPROPFIND(t, e, "/dav/projects/36/uid-caldav-test.ics", "0", PropfindResourceProperties)
		assertResponseStatus(t, propfindRec, 207)
		propfindMs := parseMultistatus(t, propfindRec)
		require.Len(t, propfindMs.Responses, 1)
		assert.Equal(t, "/dav/projects/36/uid-caldav-test.ics", propfindMs.Responses[0].Href)
		propfindEtag := getSuccessfulProp(t, propfindMs.Responses[0]).GetETag

		// Get ETag via multiget REPORT
		body := ReportCalendarMultiget("/dav/projects/36/uid-caldav-test.ics")
		reportRec := caldavREPORT(t, e, "/dav/projects/36", body)
		assertResponseStatus(t, reportRec, 207)
		reportMs := parseMultistatus(t, reportRec)
		require.Len(t, reportMs.Responses, 1)
		reportEtag := getSuccessfulProp(t, reportMs.Responses[0]).GetETag

		// ETags should match between PROPFIND and REPORT
		assert.Equal(t, propfindEtag, reportEtag,
			"ETag from PROPFIND and calendar-multiget should match")
		get := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		require.Equal(t, 200, get.Code)
		assert.Equal(t, strongResourceTag(get.Body.String()), reportEtag)
		assert.Equal(t, get.Body.String(), getSuccessfulProp(t, reportMs.Responses[0]).CalendarData)
	})
}

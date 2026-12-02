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
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStrongResourceRepresentation(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/uid-caldav-test.ics"
	get := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, get.Code)
	tag := fmt.Sprintf(`"caldav-v1-%x"`, sha256.Sum256(get.Body.Bytes()))
	assert.Equal(t, tag, get.Header().Get("ETag"))
	assert.Contains(t, get.Body.String(), "X-WR-CALNAME:")
	prop := caldavPROPFIND(t, e, path, "0", `<D:propfind xmlns:D="DAV:"><D:prop><D:getetag/></D:prop></D:propfind>`)
	require.Equal(t, http.StatusMultiStatus, prop.Code)
	assert.Contains(t, prop.Body.String(), strings.Trim(tag, `"`))
	for i := 0; i < 100; i++ {
		again := caldavGET(t, e, path)
		require.Equal(t, get.Body.String(), again.Body.String())
		require.Equal(t, tag, again.Header().Get("ETag"))
	}
}

func TestStrongPersistedWrapperTitle(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/uid-caldav-test.ics"
	get := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, get.Code)
	tag := get.Header().Get("ETag")
	s := db.NewSession()
	project, err := models.GetProjectSimpleByID(s, 36)
	require.NoError(t, err)
	project.Title = "Updated wrapper title"
	require.NoError(t, project.Update(s, &testuser15))
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	db.AssertExists(t, "projects", map[string]interface{}{"id": int64(36), "title": "Updated wrapper title"}, false)
	renamed := caldavGET(t, e, path)
	require.Contains(t, renamed.Body.String(), "X-WR-CALNAME:Updated wrapper title")
	assert.NotEqual(t, get.Body.String(), renamed.Body.String())
	assert.NotEqual(t, tag, renamed.Header().Get("ETag"))
	assert.Equal(t, strongResourceTag(renamed.Body.String()), renamed.Header().Get("ETag"))
}

func TestStrongDuplicateUIDDeltaSync(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/uid-caldav-test.ics"
	baseline := caldavGET(t, e, path)
	require.Equal(t, 200, baseline.Code)
	s := db.NewSession()
	duplicate := &models.Task{ProjectID: 36, UID: "uid-caldav-test", Title: "higher ID duplicate"}
	require.NoError(t, duplicate.Create(s, &testuser15))
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	body := fmt.Sprintf(`<D:sync-collection xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:sync-token>data:,"36-%d"</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/><C:calendar-data/></D:prop></D:sync-collection>`, time.Now().Add(-time.Second).Unix())
	rec := caldavREPORT(t, e, "/dav/projects/36/", body)
	require.Equal(t, 207, rec.Code)
	ms := parseMultistatus(t, rec)
	found := 0
	for _, r := range ms.Responses {
		if r.Href != path {
			continue
		}
		found++
		prop := getSuccessfulProp(t, r)
		assert.Equal(t, baseline.Header().Get("ETag"), prop.GetETag)
		assert.Equal(t, baseline.Body.String(), prop.CalendarData)
	}
	assert.Equal(t, 1, found)
}

func TestReviewDuplicateDeletionDelta(t *testing.T) {
	for _, changedSurvivor := range []bool{false, true} {
		t.Run(fmt.Sprint(changedSurvivor), func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/uid-caldav-test.ics"
			s := db.NewSession()
			duplicate := &models.Task{
				ProjectID: 36,
				UID:       "uid-caldav-test",
				Title:     "surviving duplicate",
			}
			require.NoError(t, duplicate.Create(s, &testuser15))
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			// Put the survivor on either side of the token without timing sleeps.
			tokenTime := time.Now().Add(-time.Minute)
			s = db.NewSession()
			stamp := tokenTime.Add(-time.Hour)
			if changedSurvivor {
				stamp = tokenTime.Add(time.Second)
			}
			_, err := s.Table("tasks").Where("id = ?", duplicate.ID).Update(map[string]interface{}{"created": stamp, "updated": stamp})
			require.NoError(t, err)
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			deleted := caldavRequest(t, e, http.MethodDelete, path, "", map[string]string{"If-Match": "*"})
			require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
			get := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, get.Code)
			require.Contains(t, get.Body.String(), "SUMMARY:surviving duplicate")
			body := fmt.Sprintf(`<D:sync-collection xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:sync-token>data:,"36-%d"</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/><C:calendar-data/></D:prop></D:sync-collection>`, tokenTime.Unix())
			rec := caldavREPORT(t, e, "/dav/projects/36/", body)
			require.Equal(t, http.StatusMultiStatus, rec.Code, rec.Body.String())
			found := 0
			for _, response := range parseMultistatus(t, rec).Responses {
				if response.Href != path {
					continue
				}
				found++
				prop := getSuccessfulProp(t, response)
				assert.Equal(t, get.Body.String(), prop.CalendarData)
				assert.Equal(t, get.Header().Get("ETag"), prop.GetETag)
			}
			assert.Equal(t, 1, found)
		})
	}
}

func TestReviewCaseDistinctUIDs(t *testing.T) {
	e := setupTestEnv(t)
	s := db.NewSession()
	for _, uid := range []string{"Review-Case", "review-case", "review-case"} {
		task := &models.Task{
			ProjectID: 36,
			UID:       uid,
			Title:     fmt.Sprintf("case candidate %s", uid),
		}
		require.NoError(t, task.Create(s, &testuser15))
	}
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	path := "/dav/projects/36/review-case.ics"
	get := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, get.Code)
	assert.Contains(t, get.Body.String(), "UID:review-case\n")
	assert.Contains(t, get.Body.String(), "SUMMARY:case candidate review-case")
	ms := parseMultistatus(t, caldavREPORT(t, e, "/dav/projects/36/", ReportCalendarMultiget(path)))
	require.Len(t, ms.Responses, 1)
	assert.Equal(t, get.Body.String(), getSuccessfulProp(t, ms.Responses[0]).CalendarData)
	deleted := caldavRequest(t, e, http.MethodDelete, path, "", map[string]string{"If-Match": "*"})
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	upper := caldavGET(t, e, "/dav/projects/36/Review-Case.ics")
	require.Equal(t, http.StatusOK, upper.Code)
	assert.Contains(t, upper.Body.String(), "UID:Review-Case\n")
	// Only the lowest exact candidate was deleted; its exact duplicate survives.
	lower := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, lower.Code)
	assert.Contains(t, lower.Body.String(), "UID:review-case\n")
}

func TestStrongResourceResponsePaths(t *testing.T) {
	e := setupTestEnv(t)
	path := "/dav/projects/36/uid-caldav-test.ics"
	get := caldavGET(t, e, path)
	require.Equal(t, 200, get.Code)
	requests := []struct {
		name, method, path, body string
		data                     bool
	}{
		{"task propfind", "PROPFIND", path, `<D:propfind xmlns:D="DAV:"><D:prop><D:getetag/></D:prop></D:propfind>`, false},
		{"collection propfind", "PROPFIND", "/dav/projects/36/", `<D:propfind xmlns:D="DAV:"><D:prop><D:getetag/></D:prop></D:propfind>`, false},
		{"query", "REPORT", "/dav/projects/36/", ReportCalendarQuery, true},
		{"multiget", "REPORT", "/dav/projects/36/", ReportCalendarMultiget(path), true},
		{"sync", "REPORT", "/dav/projects/36/", `<D:sync-collection xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:sync-token/><D:sync-level>1</D:sync-level><D:prop><D:getetag/><C:calendar-data/></D:prop></D:sync-collection>`, true},
	}
	for _, request := range requests {
		t.Run(request.name, func(t *testing.T) {
			rec := caldavRequest(t, e, request.method, request.path, request.body, map[string]string{"Depth": "1"})
			require.Equal(t, 207, rec.Code, rec.Body.String())
			ms := parseMultistatus(t, rec)
			found := 0
			for _, r := range ms.Responses {
				if r.Href != path {
					continue
				}
				found++
				prop := getSuccessfulProp(t, r)
				assert.Equal(t, get.Header().Get("ETag"), prop.GetETag)
				if request.data {
					assert.Equal(t, get.Body.String(), prop.CalendarData)
				}
			}
			assert.Equal(t, 1, found)
		})
	}
}

func TestStrongPUTResponseRefetch(t *testing.T) {
	for _, collection := range []bool{false, true} {
		name := "task"
		if collection {
			name = "collection"
		}
		t.Run(name, func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/strong-put.ics"
			putPath := path
			if collection {
				putPath = "/dav/projects/36/"
			}
			body := NewVTodo("strong-put", "persisted task").Categories("one", "two").Build()
			put := caldavPUT(t, e, putPath, body)
			require.Equal(t, http.StatusCreated, put.Code, put.Body.String())
			assert.Empty(t, put.Header().Get("ETag"))
			get := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, get.Code)
			assert.Contains(t, get.Body.String(), "CATEGORIES:")
			assert.Equal(t, fmt.Sprintf(`"caldav-v1-%x"`, sha256.Sum256(get.Body.Bytes())), get.Header().Get("ETag"))
			identical := caldavPUT(t, e, putPath, get.Body.String())
			require.Equal(t, http.StatusCreated, identical.Code)
			assert.Empty(t, identical.Header().Get("ETag"))
		})
	}
}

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
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWP06SavedFilterConcealment(t *testing.T) {
	e := setupTestEnv(t)
	for _, entry := range []string{"task", "collection", "delete"} {
		for _, condition := range []string{"*", `"stale"`, `*, "bad"`} {
			t.Run(entry+condition, func(t *testing.T) {
				method, body := http.MethodPut, NewVTodo("concealed-filter", "must not persist").Build()
				if entry == "delete" {
					method, body = http.MethodDelete, ""
				}
				headers := map[string]string{"If-Match": condition}
				responses := make([]*httptest.ResponseRecorder, 0, 2)
				for _, project := range []int{-2, -999999} {
					path := fmt.Sprintf("/dav/projects/%d/concealed-filter.ics", project)
					if entry == "collection" {
						path = fmt.Sprintf("/dav/projects/%d/", project)
					}
					responses = append(responses, caldavRequest(t, e, method, path, body, headers))
				}
				require.Equal(t, http.StatusNotFound, responses[0].Code)
				assert.Equal(t, responses[0].Code, responses[1].Code)
				assert.Equal(t, responses[0].Header().Get("Content-Type"), responses[1].Header().Get("Content-Type"))
				assert.Equal(t, responses[0].Body.String(), responses[1].Body.String())
			})
		}
	}
	db.AssertMissing(t, "tasks", map[string]interface{}{"uid": "concealed-filter"})
}

func TestWP06SuccessiveConditionalEdits(t *testing.T) {
	for _, entry := range []string{"task", "collection"} {
		t.Run(entry, func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/uid-caldav-test.ics"
			putPath := path
			if entry == "collection" {
				putPath = "/dav/projects/36/"
			}
			before := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, before.Code)
			for _, title := range []string{"first conditional edit", "second conditional edit"} {
				put := caldavRequest(t, e, http.MethodPut, putPath, NewVTodo("uid-caldav-test", title).Categories("one", "two").Build(), map[string]string{"If-Match": before.Header().Get("ETag")})
				require.Equal(t, http.StatusCreated, put.Code, put.Body.String())
				assert.Empty(t, put.Header().Get("ETag"))
				after := caldavGET(t, e, path)
				require.Equal(t, http.StatusOK, after.Code)
				require.Contains(t, after.Body.String(), "SUMMARY:"+title)
				require.Contains(t, after.Body.String(), "CATEGORIES:")
				require.NotEqual(t, before.Header().Get("ETag"), after.Header().Get("ETag"))
				require.Equal(t, strongResourceTag(after.Body.String()), after.Header().Get("ETag"))
				before = after
			}
		})
	}
}

func TestWP06OverlappingDeletes(t *testing.T) {
	for _, pair := range []string{"PUT/DELETE", "DELETE/PUT", "DELETE/DELETE"} {
		t.Run(pair, func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/uid-caldav-test.ics"
			before := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, before.Code)
			events.ClearDispatchedEvents()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			barrier := &retainedHTTPBarrier{reached: make(chan struct{}), release: make(chan struct{})}
			var once sync.Once
			release := func() { once.Do(func() { close(barrier.release) }) }
			var requests []<-chan struct{}
			defer func() {
				release()
				cancel()
				for _, done := range requests {
					select {
					case <-done:
					case <-time.After(2 * time.Second):
						t.Error("HTTP contender did not stop")
					}
				}
			}()
			s := db.NewSession()
			s.Engine().AddHook(retainedHTTPHook{})
			require.NoError(t, s.Close())
			start := func(method string, paused bool) <-chan *httptest.ResponseRecorder {
				body := ""
				if method == http.MethodPut {
					title := "committed delete contender winner"
					if paused {
						title = "rejected delete contender loser"
					}
					body = NewVTodo("uid-caldav-test", title).Categories(title).Build()
				}
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				requestContext := ctx
				if paused {
					requestContext = context.WithValue(ctx, retainedHTTPKey{}, barrier)
				}
				req = req.WithContext(requestContext)
				req.SetBasicAuth(testuser15.Username, fixturePassword)
				req.Header.Set("If-Match", before.Header().Get("ETag"))
				result := make(chan *httptest.ResponseRecorder, 1)
				done := make(chan struct{})
				requests = append(requests, done)
				go func() {
					defer close(done)
					rec := httptest.NewRecorder()
					e.ServeHTTP(rec, req)
					result <- rec
				}()
				return result
			}
			methods := strings.Split(pair, "/")
			loser := start(methods[1], true)
			select {
			case <-barrier.reached:
			case rec := <-loser:
				t.Fatalf("contender escaped barrier: %d %s", rec.Code, rec.Body.String())
			case <-ctx.Done():
				t.Fatal("contender did not reach barrier")
			}
			winner := start(methods[0], false)
			select {
			case rec := <-winner:
				want := http.StatusNoContent
				if methods[0] == http.MethodPut {
					want = http.StatusCreated
				}
				require.Equal(t, want, rec.Code, rec.Body.String())
			case <-ctx.Done():
				t.Fatal("winner did not commit while contender paused")
			}
			committed := caldavGET(t, e, path)
			if methods[0] == http.MethodPut {
				require.Equal(t, http.StatusOK, committed.Code)
				require.Contains(t, committed.Body.String(), "SUMMARY:committed delete contender winner")
				require.NotEqual(t, before.Header().Get("ETag"), committed.Header().Get("ETag"))
			} else {
				require.Equal(t, http.StatusNotFound, committed.Code)
			}
			updates := events.CountDispatchedEvents((&models.TaskUpdatedEvent{}).Name())
			deletes := events.CountDispatchedEvents((&models.TaskDeletedEvent{}).Name())
			release()
			select {
			case rec := <-loser:
				require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
			case <-ctx.Done():
				t.Fatal("loser did not finish after release")
			}
			after := caldavGET(t, e, path)
			assert.Equal(t, committed.Code, after.Code)
			assert.Equal(t, committed.Body.String(), after.Body.String())
			assert.Equal(t, committed.Header().Get("ETag"), after.Header().Get("ETag"))
			assert.Equal(t, updates, events.CountDispatchedEvents((&models.TaskUpdatedEvent{}).Name()))
			assert.Equal(t, deletes, events.CountDispatchedEvents((&models.TaskDeletedEvent{}).Name()))
			db.AssertMissing(t, "labels", map[string]interface{}{"title": "rejected delete contender loser"})
		})
	}
}

func TestETagBehavior(t *testing.T) {
	t.Run("GET returns ETag header", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		assert.Equal(t, http.StatusOK, rec.Code)

		etag := rec.Header().Get("ETag")
		require.Equal(t, strongResourceTag(rec.Body.String()), etag)
	})

	t.Run("Same resource returns same ETag on repeated GET", func(t *testing.T) {
		e := setupTestEnv(t)

		rec1 := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		rec2 := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		require.Equal(t, http.StatusOK, rec1.Code)
		require.Equal(t, http.StatusOK, rec2.Code)
		require.Equal(t, rec1.Body.String(), rec2.Body.String())
		require.Equal(t, strongResourceTag(rec1.Body.String()), rec1.Header().Get("ETag"))

		etag1 := rec1.Header().Get("ETag")
		etag2 := rec2.Header().Get("ETag")

		assert.Equal(t, etag1, etag2,
			"Same resource should return same ETag on consecutive GETs")
	})

	t.Run("ETag changes after PUT update", func(t *testing.T) {
		e := setupTestEnv(t)

		// Create a task
		vtodo := NewVTodo("etag-change-test", "ETag Change Test").Build()
		rec1 := caldavPUT(t, e, "/dav/projects/36/etag-change-test.ics", vtodo)
		require.Equal(t, http.StatusCreated, rec1.Code)
		// Hold persisted timestamps equal across the edit. This deterministically
		// exposes second-based validators without waiting for a clock boundary.
		stamp := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		setETagTestTimestamp(t, "etag-change-test", stamp)

		// Get its ETag
		rec2 := caldavGET(t, e, "/dav/projects/36/etag-change-test.ics")
		require.Equal(t, http.StatusOK, rec2.Code)
		etag1 := rec2.Header().Get("ETag")
		assert.Equal(t, strongResourceTag(rec2.Body.String()), etag1)

		// Update the task
		vtodoUpdated := NewVTodo("etag-change-test", "ETag Change Test UPDATED").
			Build()
		rec3 := caldavPUT(t, e, "/dav/projects/36/etag-change-test.ics", vtodoUpdated)
		require.True(t, rec3.Code >= 200 && rec3.Code < 300)
		setETagTestTimestamp(t, "etag-change-test", stamp)

		// Get the new ETag
		rec4 := caldavGET(t, e, "/dav/projects/36/etag-change-test.ics")
		require.Equal(t, http.StatusOK, rec4.Code)
		etag2 := rec4.Header().Get("ETag")
		assert.NotEqual(t, rec2.Body.String(), rec4.Body.String())
		assert.Equal(t, strongResourceTag(rec4.Body.String()), etag2)
		assert.NotEqual(t, etag1, etag2)
	})

	t.Run("PROPFIND ETag matches GET ETag", func(t *testing.T) {
		e := setupTestEnv(t)

		// Get ETag via GET
		getResp := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		require.Equal(t, http.StatusOK, getResp.Code)
		getETag := getResp.Header().Get("ETag")
		require.Equal(t, strongResourceTag(getResp.Body.String()), getETag)

		// Get ETag via PROPFIND
		propfindResp := caldavPROPFIND(t, e, "/dav/projects/36/uid-caldav-test.ics", "0", PropfindResourceProperties)
		require.Equal(t, http.StatusMultiStatus, propfindResp.Code)
		ms := parseMultistatus(t, propfindResp)
		require.Len(t, ms.Responses, 1)
		propfindETag := getSuccessfulProp(t, ms.Responses[0]).GetETag

		assert.Equal(t, "/dav/projects/36/uid-caldav-test.ics", ms.Responses[0].Href)
		assert.Equal(t, getETag, propfindETag)
	})

	t.Run("Different tasks have different ETags", func(t *testing.T) {
		e := setupTestEnv(t)

		rec1 := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		rec2 := caldavGET(t, e, "/dav/projects/36/uid-caldav-test-parent-task.ics")

		etag1 := rec1.Header().Get("ETag")
		etag2 := rec2.Header().Get("ETag")

		require.Equal(t, http.StatusOK, rec1.Code)
		require.Equal(t, http.StatusOK, rec2.Code)
		assert.Equal(t, strongResourceTag(rec1.Body.String()), etag1)
		assert.Equal(t, strongResourceTag(rec2.Body.String()), etag2)
		assert.NotEqual(t, etag1, etag2)
	})
}

func setETagTestTimestamp(t *testing.T, uid string, stamp time.Time) {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	n, err := s.Table("tasks").Where("uid = ?", uid).Update(map[string]interface{}{"created": stamp, "updated": stamp})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.NoError(t, s.Commit())
}

func TestCTagBehavior(t *testing.T) {
	// Apple CalendarServer getctag extension:
	// A collection-level tag that changes when any resource within is modified.
	// Used by DAVx5, Thunderbird, Apple clients for efficient sync.

	t.Run("PROPFIND on collection returns getctag", func(t *testing.T) {
		e := setupTestEnv(t)

		rec := caldavPROPFIND(t, e, "/dav/projects/36", "0", PropfindCalendarCollectionProperties)

		assertResponseStatus(t, rec, 207)
		body := rec.Body.String()

		// Check if getctag is present (it may not be — this documents the behavior)
		assert.Contains(t, body, "getctag",
			"PROPFIND on collection should include getctag property.\n"+
				"If this fails, getctag is not implemented — clients will sync less efficiently.\n"+
				"Body:\n%s", body)
	})

	t.Run("CTag changes after task is added", func(t *testing.T) {
		e := setupTestEnv(t)

		// Get initial CTag
		rec1 := caldavPROPFIND(t, e, "/dav/projects/36", "0", PropfindCalendarCollectionProperties)
		assertResponseStatus(t, rec1, 207)
		ms1 := parseMultistatus(t, rec1)
		ctag1 := getSuccessfulProp(t, ms1.Responses[0]).GetCTag

		// Add a task
		vtodo := NewVTodo("ctag-test-add", "CTag Test Add").Build()
		addRec := caldavPUT(t, e, "/dav/projects/36/ctag-test-add.ics", vtodo)
		require.True(t, addRec.Code >= 200 && addRec.Code < 300)

		// Get new CTag
		rec2 := caldavPROPFIND(t, e, "/dav/projects/36", "0", PropfindCalendarCollectionProperties)
		assertResponseStatus(t, rec2, 207)
		ms2 := parseMultistatus(t, rec2)
		ctag2 := getSuccessfulProp(t, ms2.Responses[0]).GetCTag

		if ctag1 != "" && ctag2 != "" {
			assert.NotEqual(t, ctag1, ctag2,
				"CTag should change after a task is added. Before: %s, After: %s", ctag1, ctag2)
		}
	})

	t.Run("CTag changes after task is deleted", func(t *testing.T) {
		e := setupTestEnv(t)

		// Get initial CTag
		rec1 := caldavPROPFIND(t, e, "/dav/projects/36", "0", PropfindCalendarCollectionProperties)
		assertResponseStatus(t, rec1, 207)
		ms1 := parseMultistatus(t, rec1)
		ctag1 := getSuccessfulProp(t, ms1.Responses[0]).GetCTag

		// Delete a task
		delRec := caldavDELETE(t, e, "/dav/projects/36/uid-caldav-test.ics")
		require.Equal(t, http.StatusNoContent, delRec.Code)

		// Get new CTag
		rec2 := caldavPROPFIND(t, e, "/dav/projects/36", "0", PropfindCalendarCollectionProperties)
		assertResponseStatus(t, rec2, 207)
		ms2 := parseMultistatus(t, rec2)
		ctag2 := getSuccessfulProp(t, ms2.Responses[0]).GetCTag

		if ctag1 != "" && ctag2 != "" {
			assert.NotEqual(t, ctag1, ctag2,
				"CTag should change after a task is deleted. Before: %s, After: %s", ctag1, ctag2)
		}
	})
}

func TestConditionalRequests(t *testing.T) {
	// RFC 4918 requires support for conditional requests using ETags.
	// If-Match prevents lost updates (optimistic concurrency).
	// If-None-Match prevents unnecessary downloads.

	t.Run("PUT with matching If-Match succeeds", func(t *testing.T) {
		e := setupTestEnv(t)

		// Create a task and get its ETag
		vtodo := NewVTodo("if-match-test", "If-Match Test").Build()
		caldavPUT(t, e, "/dav/projects/36/if-match-test.ics", vtodo)

		getRec := caldavGET(t, e, "/dav/projects/36/if-match-test.ics")
		etag := getRec.Header().Get("ETag")
		require.NotEmpty(t, etag, "Need an ETag for this test")

		// Update with correct If-Match
		vtodoUpdated := NewVTodo("if-match-test", "If-Match Test Updated").Build()
		rec := caldavRequest(t, e, http.MethodPut, "/dav/projects/36/if-match-test.ics", vtodoUpdated, map[string]string{
			"Content-Type": "text/calendar; charset=utf-8",
			"If-Match":     etag,
		})

		assert.True(t, rec.Code >= 200 && rec.Code < 300,
			"PUT with matching If-Match should succeed. Got %d", rec.Code)
	})

	t.Run("PUT with non-matching If-Match returns 412", func(t *testing.T) {
		e := setupTestEnv(t)

		// Create a task
		vtodo := NewVTodo("if-match-fail", "If-Match Fail Test").Build()
		caldavPUT(t, e, "/dav/projects/36/if-match-fail.ics", vtodo)

		// Try to update with wrong ETag
		vtodoUpdated := NewVTodo("if-match-fail", "Should Not Update").Build()
		rec := caldavRequest(t, e, http.MethodPut, "/dav/projects/36/if-match-fail.ics", vtodoUpdated, map[string]string{
			"Content-Type": "text/calendar; charset=utf-8",
			"If-Match":     `"wrong-etag"`,
		})

		assert.Equal(t, http.StatusPreconditionFailed, rec.Code,
			"PUT with non-matching If-Match should return 412 Precondition Failed. Got %d.\n"+
				"If this fails, the server doesn't support conditional PUT — a common CalDAV bug.", rec.Code)
	})

	t.Run("GET with matching If-None-Match returns 304", func(t *testing.T) {
		t.Skip("Known limitation: caldav-go does not implement If-None-Match conditional requests")
		e := setupTestEnv(t)

		// Get the task and its ETag
		rec1 := caldavGET(t, e, "/dav/projects/36/uid-caldav-test.ics")
		etag := rec1.Header().Get("ETag")
		require.NotEmpty(t, etag, "Need an ETag for this test")

		// Request again with If-None-Match
		rec2 := caldavRequest(t, e, http.MethodGet, "/dav/projects/36/uid-caldav-test.ics", "", map[string]string{
			"If-None-Match": etag,
		})

		assert.Equal(t, http.StatusNotModified, rec2.Code,
			"GET with matching If-None-Match should return 304 Not Modified. Got %d.\n"+
				"If this fails, the server doesn't support conditional GET — clients re-download unnecessarily.", rec2.Code)
	})
}

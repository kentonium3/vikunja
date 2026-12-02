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
	"xorm.io/xorm/contexts"
	"xorm.io/xorm/schemas"
)

type retainedHTTPKey struct{}

type retainedHTTPBarrier struct {
	once      sync.Once
	reached   chan struct{}
	release   chan struct{}
	protected bool
	firstTask string
}

type retainedHTTPHook struct{}

func (retainedHTTPHook) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	barrier, ok := c.Ctx.Value(retainedHTTPKey{}).(*retainedHTTPBarrier)
	if !ok {
		return c.Ctx, nil
	}
	sql := strings.ToUpper(c.SQL)
	viewLock := strings.Contains(sql, "FOR UPDATE") && strings.Contains(sql, "PROJECT_VIEWS")
	reservation := db.Type() == schemas.SQLITE && strings.HasPrefix(sql, "UPDATE")
	if viewLock || reservation {
		barrier.protected = true
		barrier.once.Do(func() {
			close(barrier.reached)
			select {
			case <-barrier.release:
			case <-c.Ctx.Done():
			}
		})
	}
	if barrier.protected && barrier.firstTask == "" && strings.HasPrefix(sql, "SELECT") && strings.Contains(sql, "TASKS") {
		barrier.firstTask = fmt.Sprint(c.Args[0])
	}
	return c.Ctx, c.Ctx.Err()
}

func (retainedHTTPHook) AfterProcess(c *contexts.ContextHook) error { return c.Err }

// Pause the higher-ID HTTP PUT immediately before its first protection query.
// A second view-first HTTP PUT then commits before that PUT's authoritative read.
// Parking before the query also avoids shared-cache SQLite's SQLITE_LOCKED
// behavior; no elapsed-time assumption establishes the ordering.
func TestReviewRetainedRelationHTTPOverlap(t *testing.T) {
	e := setupTestEnv(t)
	partner := &models.Task{
		ProjectID: 36,
		UID:       "retained-http-partner",
		Title:     "retained partner",
	}
	target := &models.Task{
		ProjectID: 36,
		UID:       "retained-http-target",
		Title:     "retained target",
	}
	s := db.NewSession()
	require.NoError(t, partner.Create(s, &testuser15))
	require.NoError(t, target.Create(s, &testuser15))
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	require.Less(t, partner.ID, target.ID)
	path := "/dav/projects/36/retained-http-target.ics"
	body := NewVTodo(target.UID, target.Title).RelatedToParent(partner.UID).Build()
	require.Equal(t, http.StatusCreated, caldavPUT(t, e, path, body).Code)
	before := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, before.Code)
	events.ClearDispatchedEvents()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	barrier := &retainedHTTPBarrier{
		reached: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
	var requests []<-chan struct{}
	defer func() {
		release()
		cancel()
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		for _, done := range requests {
			select {
			case <-done:
			case <-cleanup.Done():
				t.Error("overlapping HTTP request did not stop during bounded cleanup")
				return
			}
		}
	}()
	startRequest := func(title string, scheduled bool) <-chan *httptest.ResponseRecorder {
		body := NewVTodo(target.UID, title).RelatedToParent(partner.UID)
		if scheduled {
			body = body.Categories("rejected-label")
		}
		request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body.Build()))
		requestContext := ctx
		if scheduled {
			requestContext = context.WithValue(ctx, retainedHTTPKey{}, barrier)
		}
		request = request.WithContext(requestContext)
		request.SetBasicAuth(testuser15.Username, fixturePassword)
		request.Header.Set("If-Match", before.Header().Get("ETag"))
		result := make(chan *httptest.ResponseRecorder, 1)
		done := make(chan struct{})
		requests = append(requests, done)
		go func() {
			defer close(done)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, request)
			result <- rec
		}()
		return result
	}
	s = db.NewSession()
	s.Engine().AddHook(retainedHTTPHook{})
	require.NoError(t, s.Close())
	result := startRequest("rejected loser", true)
	select {
	case <-barrier.reached:
	case rec := <-result:
		t.Fatalf("PUT escaped protection before schedule: %d %s", rec.Code, rec.Body.String())
	case <-ctx.Done():
		t.Fatal("PUT did not reach protection")
	}
	// Both HTTP requests retain the lower-ID partner through the existing
	// view-first boundary, and compete to change the same target bytes.
	winnerResult := startRequest("committed overlap winner", false)
	var winner *httptest.ResponseRecorder
	select {
	case winner = <-winnerResult:
	case <-ctx.Done():
		t.Fatal("competing PUT did not complete while scheduled PUT was paused")
	}
	winnerEvents := events.CountDispatchedEvents((&models.TaskUpdatedEvent{}).Name())
	require.Equal(t, http.StatusCreated, winner.Code, winner.Body.String())
	require.Positive(t, winnerEvents, "the winning PUT must dispatch its update")
	committed := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, committed.Code)
	require.NotEqual(t, before.Body.String(), committed.Body.String())
	require.NotEqual(t, before.Header().Get("ETag"), committed.Header().Get("ETag"))
	release()
	select {
	case rec := <-result:
		require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	case <-ctx.Done():
		t.Fatal("PUT did not complete after release")
	}
	assert.Equal(t, fmt.Sprint(partner.ID), barrier.firstTask, "retained lower-ID partner must be protected before the target")
	assert.Equal(t, winnerEvents, events.CountDispatchedEvents((&models.TaskUpdatedEvent{}).Name()))
	db.AssertMissing(t, "labels", map[string]interface{}{"title": "rejected-label"})
	db.AssertExists(t, "task_relations", map[string]interface{}{
		"task_id":       target.ID,
		"other_task_id": partner.ID,
	}, false)
	after := caldavGET(t, e, path)
	require.Equal(t, http.StatusOK, after.Code)
	assert.Equal(t, committed.Body.String(), after.Body.String(), "rejected PUT must preserve every committed byte")
	assert.Equal(t, committed.Header().Get("ETag"), after.Header().Get("ETag"))
	assert.Contains(t, after.Body.String(), "SUMMARY:committed overlap winner")
	assert.Contains(t, after.Body.String(), "RELATED-TO")
	assert.NotContains(t, after.Body.String(), "rejected-label")
	assert.NotContains(t, after.Body.String(), "rejected loser")
	assert.NotEqual(t, before.Body.String(), after.Body.String())
	assert.Equal(t, strongResourceTag(after.Body.String()), after.Header().Get("ETag"))
}

// This is an HTTP consume-once check: both requests hold the original tag,
// and the second enters the router after the first has committed. It does not
// establish simultaneous engine contention or retained-edge lock ordering.
func TestStrongVersionConsumedOnce(t *testing.T) {
	for _, pair := range []string{"PUT/PUT", "PUT/DELETE", "DELETE/DELETE"} {
		t.Run(pair, func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/uid-caldav-test.ics"
			before := caldavGET(t, e, path)
			require.Equal(t, http.StatusOK, before.Code)
			headers := map[string]string{"If-Match": before.Header().Get("ETag")}
			methods := strings.Split(pair, "/")
			winnerBody := ""
			winnerStatus := http.StatusNoContent
			if methods[0] == http.MethodPut {
				winnerBody = NewVTodo("uid-caldav-test", "committed winner").Build()
				winnerStatus = http.StatusCreated
			}
			winner := caldavRequest(t, e, methods[0], path, winnerBody, headers)
			require.Equal(t, winnerStatus, winner.Code, winner.Body.String())
			committed := caldavGET(t, e, path)
			if methods[0] == http.MethodPut {
				require.Equal(t, http.StatusOK, committed.Code)
				require.Contains(t, committed.Body.String(), "SUMMARY:committed winner")
				require.NotEqual(t, before.Body.String(), committed.Body.String())
			} else {
				require.Equal(t, http.StatusNotFound, committed.Code)
			}
			loserBody := ""
			if methods[1] == http.MethodPut {
				loserBody = NewVTodo("uid-caldav-test", "rejected loser").Categories("rejected-label").Build()
			}
			loser := caldavRequest(t, e, methods[1], path, loserBody, headers)
			assert.Equal(t, http.StatusPreconditionFailed, loser.Code, loser.Body.String())
			after := caldavGET(t, e, path)
			assert.Equal(t, committed.Code, after.Code)
			assert.Equal(t, committed.Body.String(), after.Body.String())
			assert.Equal(t, committed.Header().Get("ETag"), after.Header().Get("ETag"))
		})
	}
}

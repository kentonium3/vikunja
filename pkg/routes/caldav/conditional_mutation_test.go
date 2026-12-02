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

package caldav

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"github.com/samedi/caldav-go/errs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Both adapters have resolved the same version before either contender enters
// persistence. The winner commits before the stale adapter enters its
// authoritative boundary. WP04 owns simultaneous acquisition/engine contention.
// This barrier exercises the production mutation callbacks rather
// than relying on HTTP scheduling to happen to overlap preliminary checks.
func TestConditionalMutationConsumesVersionOnce(t *testing.T) {
	for _, pair := range []string{"PUT/PUT", "PUT/DELETE", "DELETE/DELETE"} {
		t.Run(pair, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			storages := make([]*VikunjaCaldavProjectStorage, 2)
			for i := range storages {
				s := db.NewSession()
				project, err := models.GetProjectSimpleByID(s, 36)
				require.NoError(t, err)
				require.NoError(t, s.Close())
				storage := &VikunjaCaldavProjectStorage{project: &models.ProjectWithTasksAndBuckets{Project: *project}, task: &models.Task{UID: "uid-caldav-test"}, user: caldavFilterUser, requestContext: ctx}
				resource, found, err := storage.GetResource(projectPath(36) + "uid-caldav-test.ics")
				require.NoError(t, err)
				require.True(t, found)
				tag, found := resource.GetEtag()
				require.True(t, found)
				storage.condition = parseResourceCondition(http.Header{"If-Match": []string{tag}})
				storages[i] = storage
			}
			start := make(chan struct{})
			winnerCommitted := make(chan struct{})
			results := make(chan error, 2)
			var ready sync.WaitGroup
			ready.Add(2)
			for i, storage := range storages {
				go func() {
					ready.Done()
					<-start
					if i == 0 {
						defer close(winnerCommitted)
					} else {
						<-winnerCommitted
					}
					if pair == "DELETE/DELETE" || (pair == "PUT/DELETE" && i == 1) {
						results <- storage.DeleteResource("")
						return
					}
					title := "winner one"
					if i == 1 {
						title = "winner two"
					}
					_, err := storage.UpdateResource("", calendarWithTask("uid-caldav-test", "CATEGORIES:concurrent-label\r\n"+"DESCRIPTION:"+title+"\r\n"))
					results <- err
				}()
			}
			ready.Wait()
			close(start)
			winners := 0
			stale := 0
			for range 2 {
				err := <-results
				switch {
				case err == nil:
					winners++
				case errors.Is(err, ErrFalseCalDAVCondition):
					stale++
				default:
					require.NoError(t, err)
				}
			}
			assert.Equal(t, 1, winners)
			assert.Equal(t, 1, stale)
			// A third consumer of the original tag is false even after the winner has
			// released its transaction and events.
			err := storages[0].DeleteResource("")
			assert.True(t, errors.Is(err, ErrFalseCalDAVCondition) || errors.Is(err, errs.ResourceNotFoundError), "%v", err)
		})
	}
}

func TestConditionalMutationMembershipLoss(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			id := createSavedFilter(t, caldavFilterUser, `done = false`)
			storage := filterStorage(id)
			storage.task = &models.Task{UID: "uid-caldav-test"}
			resource, found, err := storage.GetResource(projectPath(id) + "uid-caldav-test.ics")
			require.NoError(t, err)
			require.True(t, found)
			tag, found := resource.GetEtag()
			require.True(t, found)
			storage.condition = parseResourceCondition(http.Header{"If-Match": []string{tag}})
			s := db.NewSession()
			task := &models.Task{ID: 40}
			require.NoError(t, task.ReadOne(s, caldavFilterUser))
			task.Done = true
			require.NoError(t, task.Update(s, caldavFilterUser))
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			if method == http.MethodPut {
				_, err = storage.UpdateResource("", calendarWithTask("uid-caldav-test", ""))
			} else {
				err = storage.DeleteResource("")
			}
			require.ErrorIs(t, err, ErrFalseCalDAVCondition)
			db.AssertExists(t, "tasks", map[string]interface{}{"id": int64(40), "done": true, "title": "Title Caldav Test"}, false)
		})
	}
}

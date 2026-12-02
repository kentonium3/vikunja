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
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"github.com/labstack/echo/v5"
	"github.com/samedi/caldav-go/errs"
	"github.com/samedi/caldav-go/handlers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
)

func TestResourceSnapshotDuplicateSelection(t *testing.T) {
	for _, collection := range []string{"real", "favorites", "saved-filter"} {
		t.Run(collection, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			id := int64(36)
			if collection == "favorites" {
				id = models.FavoritesPseudoProjectID
			}
			if collection == "saved-filter" {
				id = createSavedFilter(t, caldavFilterUser, `done = false`)
			}
			s := db.NewSession()
			low := &models.Task{ProjectID: 36, UID: "snapshot-duplicate", Title: "lowest eligible", IsFavorite: true, DueDate: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
			high := &models.Task{ProjectID: 36, UID: low.UID, Title: "higher eligible", IsFavorite: true, DueDate: low.DueDate}
			require.NoError(t, low.Create(s, caldavFilterUser))
			require.NoError(t, high.Create(s, caldavFilterUser))
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			storage := storageFor(caldavFilterUser, id)
			storage.task = &models.Task{UID: low.UID}
			path := taskURL(id, low)
			resource, found, err := storage.GetResource(path)
			require.NoError(t, err)
			require.True(t, found)
			before, _ := resource.GetContentData()
			assert.Contains(t, before, "SUMMARY:lowest eligible")
			list, err := storageFor(caldavFilterUser, id).GetResourcesByList([]string{path, path})
			require.NoError(t, err)
			require.Len(t, list, 1)
			listed, _ := list[0].GetContentData()
			assert.Equal(t, before, listed)
			// A detached resource continues to describe the bytes already captured,
			// while the next resolver evaluates current membership and eligibility.
			update := db.NewSession()
			task := &models.Task{ID: low.ID}
			require.NoError(t, task.ReadOne(update, caldavFilterUser))
			task.IsFavorite = false
			task.Done = true
			if collection == "real" {
				task.ProjectID = 38
			}
			require.NoError(t, task.Update(update, caldavFilterUser))
			require.NoError(t, update.Commit())
			require.NoError(t, update.Close())
			again, found, err := storage.GetResource(path)
			require.NoError(t, err)
			require.True(t, found)
			after, _ := again.GetContentData()
			assert.Contains(t, after, "SUMMARY:higher eligible")
			detached, _ := resource.GetContentData()
			assert.Equal(t, before, detached)
			denied := storageFor(caldavOtherUser, id)
			denied.task = &models.Task{UID: low.UID}
			_, found, err = denied.GetResource(path)
			// Favorites is actor-specific, so the other actor has an authorized empty
			// collection; real and saved collections retain concealment.
			assert.False(t, found)
			assert.Error(t, err)
		})
	}
}

func TestPostmergePermissionRevokedBeforeLock(t *testing.T) {
	for _, kind := range []string{"candidate", "partner", "archived"} {
		t.Run(kind, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			first := true
			mutated := false
			err := models.RunCalDAVMutation(context.Background(), caldavFilterUser, func(s *xorm.Session) (models.CalDAVLockSet, error) {
				selected := models.CalDAVLockSet{CandidateID: 40}
				if kind == "partner" {
					selected.TaskIDs = []int64{44}
				}
				if first {
					first = false
					can, e := (&models.Task{ID: 40}).CanUpdate(s, caldavFilterUser)
					require.NoError(t, e)
					require.True(t, can)
					if kind == "partner" {
						can, _, e = (&models.Task{ID: 44}).CanRead(s, caldavFilterUser)
						require.NoError(t, e)
						require.True(t, can)
					}
					// Commit access loss after discovery, before the mutation acquires locks.
					revoke := db.NewSession()
					projectID := int64(36)
					changes := map[string]interface{}{"owner_id": int64(1)}
					if kind == "partner" {
						projectID = 38
					}
					if kind == "archived" {
						changes = map[string]interface{}{"is_archived": true}
					}
					_, e = revoke.Table(&models.Project{}).ID(projectID).Update(changes)
					require.NoError(t, e)

					if kind != "archived" {
						_, e = revoke.Where("project_id = ? AND user_id = ?", projectID, caldavFilterUser.ID).Delete(&models.ProjectUser{})
						require.NoError(t, e)
					}
					require.NoError(t, revoke.Commit())
					require.NoError(t, revoke.Close())
				}
				return selected, nil
			}, func(*xorm.Session) error { mutated = true; return nil })
			require.Error(t, err)
			assert.False(t, mutated)

			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				rec := httptest.NewRecorder()
				c := echo.New().NewContext(httptest.NewRequest(method, "/", nil), rec)
				response := handlers.NewResponse().SetError(caldavMutationError(err))
				writeResourceResponse(c, response, &VikunjaCaldavProjectStorage{})
				assert.Equal(t, http.StatusForbidden, rec.Code, "%s lock authorization error: %v", method, err)
			}
		})
	}
}

func TestPostmergeDeletedSavedFilterConcealed(t *testing.T) {
	for _, operation := range []string{"refresh", "resolve", "PUT", "DELETE"} {
		t.Run(operation, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			id := createSavedFilter(t, caldavFilterUser, caldavFilterMatchingTasks)
			storage := storageFor(caldavFilterUser, id)
			storage.task = &models.Task{UID: "uid-caldav-test"}
			s := db.NewSession()
			require.NoError(t, storage.refreshCollection(s))
			require.NoError(t, s.Close())
			remove := db.NewSession()
			filter := &models.SavedFilter{ID: models.GetSavedFilterIDFromProjectID(id)}
			require.NoError(t, filter.Delete(remove, caldavFilterUser))
			require.NoError(t, remove.Commit())
			require.NoError(t, remove.Close())
			fresh := db.NewSession()
			defer fresh.Close()
			var err error
			switch operation {
			case "refresh":
				err = storage.refreshCollection(fresh)
			case "resolve":
				_, err = storage.resolveTask(fresh, storage.task.UID)
			case "PUT":
				_, err = storage.UpdateResource("", calendarWithTask(storage.task.UID, ""))
			case "DELETE":
				err = storage.DeleteResource("")
			}
			assert.ErrorIs(t, err, errs.ResourceNotFoundError)
		})
	}
}

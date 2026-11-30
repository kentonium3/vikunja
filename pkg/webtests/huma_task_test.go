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
	"net/http/httptest"
	"strings"
	"time"

	"testing"

	"github.com/labstack/echo/v5"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestHumaTask mirrors v1's TestTask so v2 contract parity is readable
// side-by-side. Read/update/delete address a task by its numeric id; create
// and by-index live on project-scoped paths that don't fit the harness's
// basePath/{id} shape, so those use humaRequest against a shared env.
//
// Fixture topology the matrix relies on (pkg/db/fixtures/tasks.yml +
// project shares):
//   - #1: user1's own task in project 1 (admin) — readable/updatable/deletable.
//   - #14: project shared read-only via team — forbidden to write/delete.
//   - #34: project 20, private to user13 — invisible to user1.
//   - project 6: shared read-only; project 7/8: shared write/admin via team.
func TestHumaTask(t *testing.T) {
	testHandler := webHandlerTestV2{
		user:     &testuser1,
		basePath: "/api/v2/tasks",
		idParam:  "task",
		t:        t,
	}

	t.Run("ReadOne", func(t *testing.T) {
		t.Run("Normal", func(t *testing.T) {
			rec, err := testHandler.testReadOneWithUser(nil, map[string]string{"task": "1"})
			require.NoError(t, err)
			assert.Contains(t, rec.Body.String(), `"id":1`)
			assert.Contains(t, rec.Body.String(), `"title":"task #1"`)
			assert.Contains(t, rec.Body.String(), `"max_permission":2`) // owner = admin
			assert.NotEmpty(t, rec.Result().Header.Get("ETag"))
		})
		t.Run("Nonexisting", func(t *testing.T) {
			_, err := testHandler.testReadOneWithUser(nil, map[string]string{"task": "99999"})
			require.Error(t, err)
			// CanRead resolves the task before the project check, so a missing
			// task surfaces as 404, not the 403 the label read uses.
			assert.Equal(t, http.StatusNotFound, getHTTPErrorCode(err))
		})
		t.Run("Forbidden - private project", func(t *testing.T) {
			// Task #34 lives in project 20, private to user13.
			_, err := testHandler.testReadOneWithUser(nil, map[string]string{"task": "34"})
			require.Error(t, err)
			assert.Equal(t, http.StatusForbidden, getHTTPErrorCode(err))
		})
	})

	// The v2 harness loads fixtures once and reuses the env across subtests,
	// so each mutating subtest targets a distinct task to stay order-independent
	// (unlike v1's webHandlerTest, which reloads fixtures per request).
	t.Run("Update", func(t *testing.T) {
		t.Run("Normal", func(t *testing.T) {
			rec, err := testHandler.testUpdateWithUser(nil, map[string]string{"task": "3"}, `{"title":"Lorem Ipsum"}`)
			require.NoError(t, err)
			assert.Contains(t, rec.Body.String(), `"title":"Lorem Ipsum"`)
			assert.NotContains(t, rec.Body.String(), `"title":"task #3 high prio"`)
		})
		t.Run("Move to another project", func(t *testing.T) {
			rec, err := testHandler.testUpdateWithUser(nil, map[string]string{"task": "4"}, `{"project_id":7}`)
			require.NoError(t, err)
			assert.Contains(t, rec.Body.String(), `"project_id":7`)
		})
		t.Run("Nonexisting", func(t *testing.T) {
			_, err := testHandler.testUpdateWithUser(nil, map[string]string{"task": "99999"}, `{"title":"x"}`)
			require.Error(t, err)
			assert.Equal(t, http.StatusNotFound, getHTTPErrorCode(err))
		})
		t.Run("Forbidden - read-only share", func(t *testing.T) {
			_, err := testHandler.testUpdateWithUser(nil, map[string]string{"task": "14"}, `{"title":"x"}`)
			require.Error(t, err)
			assert.Equal(t, http.StatusForbidden, getHTTPErrorCode(err))
		})
		t.Run("Forbidden - move into a project the user can't write", func(t *testing.T) {
			_, err := testHandler.testUpdateWithUser(nil, map[string]string{"task": "5"}, `{"project_id":20}`)
			require.Error(t, err)
			assertHandlerErrorCode(t, err, models.ErrorCodeGenericForbidden)
		})
	})

	t.Run("Delete", func(t *testing.T) {
		t.Run("Normal", func(t *testing.T) {
			rec, err := testHandler.testDeleteWithUser(nil, map[string]string{"task": "2"})
			require.NoError(t, err)
			assert.Equal(t, http.StatusNoContent, rec.Code)
			assert.Empty(t, rec.Body.String())

			// The task is soft-deleted: gone through the API, still in the db
			_, err = testHandler.testReadOneWithUser(nil, map[string]string{"task": "2"})
			require.Error(t, err)
			assert.Equal(t, http.StatusNotFound, getHTTPErrorCode(err))

			collection := humaRequest(t, testHandler.e, http.MethodGet, "/api/v2/projects/1/tasks", "", humaTokenFor(t, &testuser1), "")
			require.Equal(t, http.StatusOK, collection.Code)
			for _, raw := range decodePaginatedTaskItems(t, collection) {
				var item struct {
					ID int64 `json:"id"`
				}
				require.NoError(t, json.Unmarshal(raw, &item))
				assert.NotEqual(t, int64(2), item.ID, "the soft-deleted task must not appear in the project collection")
			}

			db.AssertCount(t, "tasks", builder.And(builder.Eq{"id": 2}, builder.NotNull{"deleted_at"}), 1)
		})
		t.Run("Nonexisting", func(t *testing.T) {
			_, err := testHandler.testDeleteWithUser(nil, map[string]string{"task": "99999"})
			require.Error(t, err)
			assert.Equal(t, http.StatusNotFound, getHTTPErrorCode(err))
		})
		t.Run("Forbidden - read-only share", func(t *testing.T) {
			_, err := testHandler.testDeleteWithUser(nil, map[string]string{"task": "14"})
			require.Error(t, err)
			assert.Equal(t, http.StatusForbidden, getHTTPErrorCode(err))
		})
		t.Run("Shared via team write", func(t *testing.T) {
			rec, err := testHandler.testDeleteWithUser(nil, map[string]string{"task": "16"})
			require.NoError(t, err)
			assert.Equal(t, http.StatusNoContent, rec.Code)
		})
	})
}

// TestHumaTask_Create covers the project-scoped create path, which the harness
// basePath shape can't express. Mirrors v1's TestTask/Create matrix.
func TestHumaTask_Create(t *testing.T) {
	h := webHandlerTestV2{user: &testuser1, t: t}
	require.NoError(t, h.ensureEnv())

	create := func(project, body string) *httptest.ResponseRecorder {
		return humaRequest(t, h.e, http.MethodPost, "/api/v2/projects/"+project+"/tasks", body, humaTokenFor(t, &testuser1), "")
	}

	t.Run("Normal", func(t *testing.T) {
		rec := create("1", `{"title":"Lorem Ipsum"}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"title":"Lorem Ipsum"`)
		assert.Contains(t, rec.Body.String(), `"project_id":1`)
	})
	t.Run("Project id from body is ignored - URL wins", func(t *testing.T) {
		rec := create("1", `{"title":"url wins","project_id":7}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"project_id":1`)
		assert.NotContains(t, rec.Body.String(), `"project_id":7`)
	})
	t.Run("Read-only index is ignored", func(t *testing.T) {
		// Reload so project 1's counter (fixture: 34) is deterministic despite earlier subtests advancing it.
		require.NoError(t, db.LoadFixtures())

		rec := create("1", `{"title":"client index","index":9223372036854775807}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		first := &models.Task{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), first))
		assert.Equal(t, int64(35), first.Index)

		rec = create("1", `{"title":"next index"}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		next := &models.Task{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), next))
		assert.Equal(t, int64(36), next.Index)
	})
	t.Run("Returns the stored position for every view", func(t *testing.T) {
		rec := create("1", `{"title":"positioned"}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		created := &models.Task{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), created))

		s := db.NewSession()
		defer s.Close()
		stored := []*models.TaskPosition{}
		require.NoError(t, s.Where("task_id = ?", created.ID).OrderBy("project_view_id asc").Find(&stored))
		require.NotEmpty(t, stored)
		assertPositionsMatch(t, stored, created.Positions)
	})
	t.Run("Nonexisting project", func(t *testing.T) {
		rec := create("9999", `{"title":"x"}`)
		assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeProjectDoesNotExist))
	})
	t.Run("Forbidden - private project", func(t *testing.T) {
		rec := create("20", `{"title":"x"}`)
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})
	t.Run("Forbidden - read-only share", func(t *testing.T) {
		rec := create("6", `{"title":"x"}`)
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})
	t.Run("Shared via team write", func(t *testing.T) {
		rec := create("7", `{"title":"Lorem Ipsum"}`)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"title":"Lorem Ipsum"`)
	})
	t.Run("Empty title is rejected", func(t *testing.T) {
		rec := create("1", `{"title":""}`)
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, "body: %s", rec.Body.String())
	})
}

func assertPositionsMatch(t *testing.T, stored, returned []*models.TaskPosition) {
	t.Helper()
	byView := func(positions []*models.TaskPosition) map[int64]float64 {
		m := make(map[int64]float64, len(positions))
		for _, p := range positions {
			m[p.ProjectViewID] = p.Position
		}
		return m
	}
	assert.Equal(t, byView(stored), byView(returned))
}

// TestHumaTask_ReadByIndex covers the by-index route, including the textual
// project-identifier resolution that v1 does in echo middleware. Mirrors v1's
// TestTaskByProjectIndex and TestTask/ReadOneByIndex.
func TestHumaTask_ReadByIndex(t *testing.T) {
	h := webHandlerTestV2{user: &testuser1, t: t}
	require.NoError(t, h.ensureEnv())

	get := func(project, index string) *httptest.ResponseRecorder {
		return humaRequest(t, h.e, http.MethodGet,
			fmt.Sprintf("/api/v2/projects/%s/tasks/by-index/%s", project, index), "", humaTokenFor(t, &testuser1), "")
	}

	t.Run("By numeric project id", func(t *testing.T) {
		rec := get("1", "1")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"id":1`)
		assert.Contains(t, rec.Body.String(), `"index":1`)
	})
	t.Run("By textual project identifier", func(t *testing.T) {
		// Project 1 has identifier "TEST1".
		rec := get("TEST1", "1")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"id":1`)
	})
	t.Run("Identifier match is case-insensitive", func(t *testing.T) {
		rec := get("test1", "1")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"id":1`)
	})
	t.Run("Unknown identifier returns ErrProjectDoesNotExist", func(t *testing.T) {
		rec := get("does-not-exist", "1")
		assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeProjectDoesNotExist))
	})
	t.Run("Nonexistent index returns 404", func(t *testing.T) {
		rec := get("1", "99999")
		assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	})
	t.Run("No permission returns 403", func(t *testing.T) {
		// Project 2 is inaccessible to user1; must be 403, not a 404 oracle.
		rec := get("2", "1")
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})
	t.Run("Trashed task returns ErrTaskIsInTrash", func(t *testing.T) {
		rec := get("1", "34")
		assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeTaskIsInTrash))

		rec = humaRequest(t, h.e, http.MethodGet, "/api/v2/projects/1/tasks/by-index/34", "", humaTokenFor(t, &testuser13), "")
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})
}

func TestHumaTask_ReadByIndexAliases(t *testing.T) {
	h := webHandlerTestV2{user: &testuser1, t: t}
	require.NoError(t, h.ensureEnv())
	token := humaTokenFor(t, &testuser1)

	s := db.NewSession()
	_, err := s.Insert(
		&models.TaskIndexAlias{ProjectID: 3, Index: 90, TaskID: 1},
		&models.TaskIndexAlias{ProjectID: 3, Index: 91, TaskID: 2},
		&models.TaskIndexAlias{ProjectID: 3, Index: 92, TaskID: 34},
		&models.TaskIndexAlias{ProjectID: 3, Index: 93, TaskID: 1},
		&models.TaskIndexAlias{ProjectID: 3, Index: 94, TaskID: 12},
		&models.TaskIndexAlias{ProjectID: 3, Index: 95, TaskID: 99999},
		&models.TaskIndexAlias{ProjectID: 4, Index: 90, TaskID: 1},
		&models.TaskIndexAlias{ProjectID: 1, Index: 1, TaskID: 13},
		&models.TaskIndexAlias{ProjectID: 2, Index: 1, TaskID: 1},
	)
	require.NoError(t, err)
	require.NoError(t, (&models.Task{ID: 2}).Delete(s, &testuser1))
	moved := &models.Task{ID: 12, ProjectID: 7}
	require.NoError(t, moved.Update(s, &testuser1))
	require.Equal(t, int64(2), moved.Index)
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())

	get := func(path string) *httptest.ResponseRecorder {
		return humaRequest(t, h.e, http.MethodGet, path, "", token, "")
	}

	t.Run("redirect preserves the raw query", func(t *testing.T) {
		rec := get("/api/v2/projects/3/tasks/by-index/90?expand=comments&expand=reactions&format=markdown")
		require.Equal(t, http.StatusTemporaryRedirect, rec.Code, "body: %s", rec.Body.String())
		assert.Equal(t, "/api/v2/projects/1/tasks/by-index/1?expand=comments&expand=reactions&format=markdown", rec.Header().Get("Location"))
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	})

	t.Run("multiple aliases redirect directly to the current address", func(t *testing.T) {
		for _, index := range []string{"90", "93"} {
			rec := get("/api/v2/projects/3/tasks/by-index/" + index)
			require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
			assert.Equal(t, "/api/v2/projects/1/tasks/by-index/1", rec.Header().Get("Location"))
		}
	})

	t.Run("a later move changes the redirect destination", func(t *testing.T) {
		rec := get("/api/v2/projects/3/tasks/by-index/94")
		require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
		assert.Equal(t, "/api/v2/projects/7/tasks/by-index/2", rec.Header().Get("Location"))

		s := db.NewSession()
		movedAgain := &models.Task{ID: 12, ProjectID: 1}
		require.NoError(t, movedAgain.Update(s, &testuser1))
		require.Equal(t, int64(35), movedAgain.Index)
		require.NoError(t, s.Commit())
		require.NoError(t, s.Close())

		rec = get("/api/v2/projects/3/tasks/by-index/94")
		require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
		assert.Equal(t, "/api/v2/projects/1/tasks/by-index/35", rec.Header().Get("Location"))
	})

	t.Run("current task wins over an inconsistent alias", func(t *testing.T) {
		rec := get("/api/v2/projects/1/tasks/by-index/1")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"id":1`)
		assert.Empty(t, rec.Header().Get("Location"))
	})

	t.Run("direct permission errors do not fall back", func(t *testing.T) {
		rec := get("/api/v2/projects/2/tasks/by-index/1")
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		assert.Empty(t, rec.Header().Get("Location"))
	})

	t.Run("unauthorized alias target is forbidden without a location", func(t *testing.T) {
		rec := get("/api/v2/projects/3/tasks/by-index/92")
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		assert.Empty(t, rec.Header().Get("Location"))
	})

	t.Run("alias in an unreadable source project is forbidden without a location", func(t *testing.T) {
		rec := get("/api/v2/projects/4/tasks/by-index/90")
		assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		assert.Empty(t, rec.Header().Get("Location"))
	})

	t.Run("missing aliases and targets return not found", func(t *testing.T) {
		for _, index := range []string{"91", "95", "999"} {
			rec := get("/api/v2/projects/3/tasks/by-index/" + index)
			assert.Equal(t, http.StatusNotFound, rec.Code, "index %s body: %s", index, rec.Body.String())
			assert.Empty(t, rec.Header().Get("Location"))
		}
	})
}

func TestHumaTask_ReadByIndexOpenAPI(t *testing.T) {
	e, err := setupTestEnv()
	require.NoError(t, err)

	rec := humaRequest(t, e, http.MethodGet, "/api/v2/openapi.json", "", "", "")
	require.Equal(t, http.StatusOK, rec.Code)

	var spec map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &spec))
	paths, ok := spec["paths"].(map[string]any)
	require.True(t, ok)
	path, ok := paths["/projects/{project}/tasks/by-index/{index}"].(map[string]any)
	require.True(t, ok)
	operation, ok := path["get"].(map[string]any)
	require.True(t, ok)
	responses, ok := operation["responses"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, responses, "200")
	redirect, ok := responses["307"].(map[string]any)
	require.True(t, ok)
	headers, ok := redirect["headers"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, headers, "Location")
	assert.Contains(t, headers, "Cache-Control")

	defaultError, ok := responses["default"].(map[string]any)
	require.True(t, ok)
	content, ok := defaultError["content"].(map[string]any)
	require.True(t, ok)
	problem, ok := content["application/problem+json"].(map[string]any)
	require.True(t, ok)
	schema, ok := problem["schema"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "#/components/schemas/VikunjaErrorModel", schema["$ref"])
}

// TestHumaTask_Expand asserts the expand query param populates the extra,
// more expensive fields, is repeatable (explode), and rejects unknown values.
// comment_count and reactions are genuinely gated on the flag, so they prove
// the param is wired through; subtasks-as-related-tasks load regardless.
func TestHumaTask_Expand(t *testing.T) {
	h := webHandlerTestV2{user: &testuser1, t: t}
	require.NoError(t, h.ensureEnv())
	tok := humaTokenFor(t, &testuser1)

	t.Run("absent leaves expand-gated fields empty", func(t *testing.T) {
		rec := humaRequest(t, h.e, http.MethodGet, "/api/v2/tasks/1", "", tok, "")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.NotContains(t, rec.Body.String(), `"comment_count":`)
		assert.NotContains(t, rec.Body.String(), `"reactions":{`)
	})
	t.Run("comment_count", func(t *testing.T) {
		rec := humaRequest(t, h.e, http.MethodGet, "/api/v2/tasks/1?expand=comment_count", "", tok, "")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"comment_count":`, "comment_count must be present: %s", rec.Body.String())
	})
	t.Run("reactions", func(t *testing.T) {
		// Task #1 has reaction fixture #1.
		rec := humaRequest(t, h.e, http.MethodGet, "/api/v2/tasks/1?expand=reactions", "", tok, "")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"reactions":{`, "reactions must be embedded: %s", rec.Body.String())
	})
	t.Run("repeated param applies every value", func(t *testing.T) {
		// explode binding: both ?expand= values take effect, not just the first.
		rec := humaRequest(t, h.e, http.MethodGet, "/api/v2/tasks/1?expand=comment_count&expand=reactions", "", tok, "")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"comment_count":`)
		assert.Contains(t, rec.Body.String(), `"reactions":{`)
	})
	t.Run("invalid value is rejected", func(t *testing.T) {
		rec := humaRequest(t, h.e, http.MethodGet, "/api/v2/tasks/1?expand=bogus", "", tok, "")
		// enum on the query param makes Huma reject it as a 422 before the handler.
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, "body: %s", rec.Body.String())
	})
}

// TestHumaTask_ETagReturns304 covers the v2-only conditional-read behaviour.
func TestHumaTask_ETagReturns304(t *testing.T) {
	e, err := setupTestEnv()
	require.NoError(t, err)
	token := humaTokenFor(t, &testuser1)

	rec := humaRequest(t, e, http.MethodGet, "/api/v2/tasks/1", "", token, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	etag := rec.Header().Get("ETag")
	require.NotEmpty(t, etag)

	req := httptest.NewRequest(http.MethodGet, "/api/v2/tasks/1", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotModified, rec.Code, "body: %s", rec.Body.String())
}

// Use private IDs/indexes and restore the shared fixtures after
// each case. Setup is committed before HTTP requests open their own sessions.
func wp04Fixture(t *testing.T) (*echo.Echo, string) {
	t.Helper()
	e, err := setupTestEnv()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.LoadFixtures()) })
	s := db.NewSession()
	for _, task := range []*models.Task{
		{ID: 9000, Index: 9000, ProjectID: 1, Title: "wp04 dependant", CreatedByID: 1},
		{ID: 9001, Index: 9001, ProjectID: 1, Title: "wp04 prerequisite", CreatedByID: 1, Description: "<p>Readable header</p>"},
	} {
		_, err = s.Insert(task)
		require.NoError(t, err)
	}
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	return e, humaTokenFor(t, &testuser1)
}

func wp04Object(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

func readTaskJSON(t *testing.T, e *echo.Echo, token, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := humaRequest(t, e, http.MethodGet, path, "", token, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	return rec, wp04Object(t, rec)
}

func wp04Groups(t *testing.T, task map[string]any) map[string]any {
	t.Helper()
	groups, ok := task["relations"].(map[string]any)
	require.True(t, ok, "projected task must carry relations: %v", task["id"])
	require.Len(t, groups, 5)
	for _, concern := range []string{"hierarchy", "dependency", "duplication", "lineage", "association"} {
		_, ok := groups[concern].([]any)
		assert.True(t, ok, "%s must be an array, including when empty", concern)
	}
	return groups
}

func wp04State(t *testing.T, task map[string]any, count int) {
	t.Helper()
	assert.Equal(t, float64(count), task["blocking_count"], "loaded zero must not be omitted") //nolint:testifylint // JSON integer values must match exactly.
	assert.Equal(t, count > 0, task["is_blocked"], "loaded false must not be omitted")
	assert.NotContains(t, task, "relation_state")
}

func wp04Relation(t *testing.T, e *echo.Echo, token, kind string) {
	t.Helper()
	rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/9000/relations",
		fmt.Sprintf(`{"other_task_id":9001,"relation_kind":%q}`, kind), token, "")
	require.Equal(t, http.StatusCreated, rec.Code, "relation setup: %s", rec.Body.String())
}

func TestHumaTaskRelations_Projection(t *testing.T) {
	for _, path := range []string{"/api/v2/tasks/9000", "/api/v2/projects/1/tasks/by-index/9000", "/api/v2/projects/TEST1/tasks/by-index/9000"} {
		t.Run(path, func(t *testing.T) {
			e, token := wp04Fixture(t)
			wp04Relation(t, e, token, "blocked")
			_, task := readTaskJSON(t, e, token, path+"?format=markdown")
			assert.Equal(t, float64(9000), task["id"])          //nolint:testifylint // JSON integer values must match exactly.
			assert.Equal(t, float64(2), task["max_permission"]) //nolint:testifylint // JSON integer values must match exactly.
			assert.NotContains(t, task, "body")
			assert.NotContains(t, task, "blocking_count")
			assert.NotContains(t, task, "is_blocked")
			headers := task["related_tasks"].(map[string]any)["blocked"].([]any)
			require.Len(t, headers, 1)
			header := headers[0].(map[string]any)
			assert.Equal(t, float64(9001), header["id"]) //nolint:testifylint // JSON integer values must match exactly.
			assert.Equal(t, "Readable header", strings.TrimSpace(header["description"].(string)))
			assert.NotContains(t, header, "relations")
			assert.NotContains(t, header, "blocking_count")
			groups := wp04Groups(t, task)
			assert.Equal(t, []any{map[string]any{"other_task_id": float64(9001), "relation_kind": "blocked", "role": "prerequisite", "strength": "hard"}}, groups["dependency"])
		})
	}
}

func TestHumaTaskRelations_Expansion(t *testing.T) {
	for _, query := range []string{"expand=relation_state", "expand=relation_state&expand=relation_state", "expand=relation_state&expand=comment_count"} {
		t.Run(query, func(t *testing.T) {
			e, token := wp04Fixture(t)
			wp04Relation(t, e, token, "blocked")
			invalid := humaRequest(t, e, http.MethodGet, "/api/v2/tasks/9000?"+query+"&expand=bogus", "", token, "")
			assert.Equal(t, http.StatusUnprocessableEntity, invalid.Code)
			_, task := readTaskJSON(t, e, token, "/api/v2/tasks/9000?"+query)
			wp04Groups(t, task)
			wp04State(t, task, 1)
			if strings.Contains(query, "comment_count") {
				assert.Equal(t, float64(0), task["comment_count"]) //nolint:testifylint // JSON integer values must match exactly.
			}
			_, inverse := readTaskJSON(t, e, token, "/api/v2/tasks/9001?"+query)
			wp04State(t, inverse, 0)
		})
	}
}

func TestHumaTaskRelations_Conditional(t *testing.T) {
	for _, path := range []string{"/api/v2/tasks/9000", "/api/v2/projects/1/tasks/by-index/9000", "/api/v2/projects/TEST1/tasks/by-index/9000"} {
		t.Run(path, func(t *testing.T) {
			e, token := wp04Fixture(t)
			wp04Relation(t, e, token, "blocked")
			request := func(expanded bool, etag, ims string) *httptest.ResponseRecorder {
				target := path
				if expanded {
					target += "?expand=relation_state"
				}
				req := httptest.NewRequest(http.MethodGet, target, nil)
				req.Header.Set("Authorization", "Bearer "+token)
				if etag != "" {
					req.Header.Set("If-None-Match", etag)
				}
				if ims != "" {
					req.Header.Set("If-Modified-Since", ims)
				}
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, req)
				return rec
			}
			legacy := request(false, "", "")
			require.Equal(t, http.StatusOK, legacy.Code)
			assert.Equal(t, http.StatusNotModified, request(false, legacy.Header().Get("ETag"), "").Code)
			first := request(true, "", "")
			require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			task := wp04Object(t, first)
			wp04State(t, task, 1)
			etag := first.Header().Get("ETag")
			assert.NotEqual(t, legacy.Header().Get("ETag"), etag)
			assert.Equal(t, http.StatusNotModified, request(true, etag, "").Code)
			// A far-future IMS matches the unchanged base timestamp but proves no
			// freshness for the derived representation, with or without stale ETag.
			ims := time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat)
			assert.Equal(t, http.StatusOK, request(true, "", ims).Code)
			s := db.NewSession()
			_, err := s.ID(9001).Cols("done").Update(&models.Task{Done: true})
			require.NoError(t, err)
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			changed := request(true, etag, ims)
			require.Equal(t, http.StatusOK, changed.Code, changed.Body.String())
			after := wp04Object(t, changed)
			wp04State(t, after, 0)
			assert.Equal(t, task["updated"], after["updated"], "prerequisite completion must not touch dependant Updated")
			assert.NotEqual(t, etag, changed.Header().Get("ETag"))
			assert.Equal(t, http.StatusNotModified, request(true, changed.Header().Get("ETag"), "").Code)
			assert.Equal(t, http.StatusNotModified, request(false, legacy.Header().Get("ETag"), "").Code)
		})
	}
}

func TestHumaTaskRelations_Redirect(t *testing.T) {
	e, token := wp04Fixture(t)
	s := db.NewSession()
	_, err := s.Insert(&models.TaskIndexAlias{ProjectID: 1, Index: 8999, TaskID: 9000}, &models.TaskIndexAlias{ProjectID: 2, Index: 8999, TaskID: 9000}, &models.TaskIndexAlias{ProjectID: 1, Index: 8998, TaskID: 13})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	query := "?expand=relation_state&expand=comment_count&format=markdown"
	// Existing unexpanded redirect is the successful same-fixture control.
	plain := humaRequest(t, e, http.MethodGet, "/api/v2/projects/1/tasks/by-index/8999", "", token, "")
	require.Equal(t, http.StatusTemporaryRedirect, plain.Code, plain.Body.String())
	rec := humaRequest(t, e, http.MethodGet, "/api/v2/projects/1/tasks/by-index/8999"+query, "", token, "")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code, rec.Body.String())
	assert.Equal(t, "/api/v2/projects/1/tasks/by-index/9000"+query, rec.Header().Get("Location"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	for _, path := range []string{"/api/v2/projects/2/tasks/by-index/8999", "/api/v2/projects/1/tasks/by-index/8998"} {
		denied := humaRequest(t, e, http.MethodGet, path+query, "", token, "")
		assert.Equal(t, http.StatusForbidden, denied.Code, denied.Body.String())
		assert.Empty(t, denied.Header().Get("Location"))
	}
	_, current := readTaskJSON(t, e, token, rec.Header().Get("Location"))
	wp04Groups(t, current)
	wp04State(t, current, 0)
}

func TestHumaTaskRelations_LegacyAndWriteShapes(t *testing.T) {
	e, token := wp04Fixture(t)
	wp04Relation(t, e, token, "blocked")
	for _, path := range []string{"/api/v1/tasks/9000", "/api/v1/tasks/9000?expand=comment_count"} {
		_, body := readTaskJSON(t, e, token, path)
		assert.NotContains(t, body, "relations")
		assert.NotContains(t, body, "blocking_count")
	}
	v1Expansion := humaRequest(t, e, http.MethodGet, "/api/v1/tasks/9000?expand=relation_state", "", token, "")
	assert.Equal(t, http.StatusPreconditionFailed, v1Expansion.Code, v1Expansion.Body.String())
	v1write := humaRequest(t, e, http.MethodPut, "/api/v1/tasks/9000/relations", `{"other_task_id":9001,"relation_kind":"follows"}`, token, "")
	require.Equal(t, http.StatusCreated, v1write.Code, v1write.Body.String())
	for _, write := range []struct{ path, body string }{
		{"/api/v2/projects/1/tasks", `{"title":"wp04 create"}`},
		{"/api/v2/projects/1/tasks/bulk", `{"tasks":[{"title":"wp04 bulk"}]}`},
		{"/api/v2/tasks/9000/duplicate", `{}`},
	} {
		rec := humaRequest(t, e, http.MethodPost, write.path, write.body, token, "")
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), `"relations":`)
		assert.NotContains(t, rec.Body.String(), `"blocking_count":`)
		assert.NotContains(t, rec.Body.String(), `"is_blocked":`)
	}
	_, expanded := readTaskJSON(t, e, token, "/api/v2/tasks/9000?expand=relation_state")
	wp04State(t, expanded, 1)
	wp04Groups(t, expanded)
}

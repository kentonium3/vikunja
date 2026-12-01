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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/files"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/migration"
	vikunjafile "code.vikunja.io/api/pkg/modules/migration/vikunja-file"
	"code.vikunja.io/api/pkg/notifications"
	"code.vikunja.io/api/pkg/user"
	"github.com/labstack/echo/v5"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskDuplicateV2 covers POST /tasks/{task}/duplicate. It drives the
// Echo+Huma stack directly (humaRequest/humaTokenFor) because webHandlerTestV2's
// buildURL only models base[/{id}] paths, not action sub-paths.
func TestTaskDuplicateV2(t *testing.T) {
	t.Run("duplicates an accessible task", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		token := humaTokenFor(t, &testuser1)

		// Task 2 lives in project 1, which testuser1 owns.
		const sourceTaskID int64 = 2
		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/2/duplicate", ``, token, "")
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"duplicated_task"`)
		assert.Contains(t, rec.Body.String(), `"title":"task #2 done"`)

		// A returned original task would also pass the title check above; assert a new id.
		var resp struct {
			DuplicatedTask struct {
				ID int64 `json:"id"`
			} `json:"duplicated_task"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.NotZero(t, resp.DuplicatedTask.ID, "duplicated task should have an id")
		assert.NotEqual(t, sourceTaskID, resp.DuplicatedTask.ID, "duplicated task must have a new id, not the source task's")
		// Preservation controls: duplicate response and completion reset stay unchanged.
		var write struct {
			Task map[string]any `json:"duplicated_task"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &write))
		assert.Equal(t, false, write.Task["done"])
		for _, field := range []string{"relations", "blocking_count", "is_blocked"} {
			assert.NotContains(t, write.Task, field)
		}
		for _, edge := range []struct {
			from, to   int64
			kind, role string
		}{
			{resp.DuplicatedTask.ID, sourceTaskID, "copiedfrom", "source"},
			{sourceTaskID, resp.DuplicatedTask.ID, "copiedto", "copy"},
		} {
			db.AssertExists(t, "task_relations", map[string]interface{}{"task_id": edge.from, "other_task_id": edge.to, "relation_kind": edge.kind}, false)
			assertWriterV2Relation(t, e, token, edge.from, edge.to, "lineage", edge.kind, edge.role)
		}
	})

	t.Run("returns the stored positions of the duplicate", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)

		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/2/duplicate", ``, humaTokenFor(t, &testuser1), "")
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		resp := &models.TaskDuplicate{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), resp))

		s := db.NewSession()
		defer s.Close()
		stored := []*models.TaskPosition{}
		require.NoError(t, s.Where("task_id = ?", resp.Task.ID).Find(&stored))
		require.NotEmpty(t, stored)
		assertPositionsMatch(t, stored, resp.Task.Positions)
	})

	t.Run("nonexistent source task", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		token := humaTokenFor(t, &testuser1)

		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/99999/duplicate", `{}`, token, "")
		// Missing source task yields ErrTaskDoesNotExist (404), not the 403 of the permission cases below.
		require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())

		// v1's TestTaskDuplicate asserts the specific domain error code
		// (ErrCodeTaskDoesNotExist) here. v2 carries that code as the numeric
		// `code` field of the RFC 9457 problem+json body, so assert on it to
		// keep 1:1 parity with v1 rather than only checking the 404 status.
		assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeTaskDoesNotExist), "body must surface ErrCodeTaskDoesNotExist; body: %s", rec.Body.String())
	})

	t.Run("no read on source task is forbidden", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		// testuser15 cannot read task 1 (project 1, owned by testuser1).
		token := humaTokenFor(t, &testuser15)

		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/1/duplicate", `{}`, token, "")
		require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})

	t.Run("read but no write on source project is forbidden", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		// Task 32 lives in project 3, on which testuser1 has read-only access:
		// CanRead passes, CanUpdate on the project fails, so CanCreate denies.
		token := humaTokenFor(t, &testuser1)

		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/32/duplicate", `{}`, token, "")
		require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	})
}

// Assert grouping on writer-created tasks using each caller's preservation fixture.
func assertWriterV2Relation(t *testing.T, e *echo.Echo, token string, from, to int64, concern, kind, role string) {
	t.Helper()
	rec := humaRequest(t, e, http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d?expand=relation_state", from), "", token, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var read map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &read))
	relations, ok := read["relations"].(map[string]any)
	require.True(t, ok, "grouped relations must be present")
	refs, ok := relations[concern].([]any)
	require.True(t, ok, "concern must be an array")
	assert.Contains(t, refs, map[string]any{"other_task_id": float64(to), "relation_kind": kind, "role": role})
	assert.Equal(t, float64(0), read["blocking_count"]) //nolint:testifylint // JSON integer values must match exactly.
	assert.Equal(t, false, read["is_blocked"])
}

func TestTaskDuplicateNativeRoundtripCompatibility(t *testing.T) {
	e, err := setupTestEnv()
	require.NoError(t, err)
	files.InitTestFileFixtures(t)
	notifications.Fake()
	t.Cleanup(notifications.Unfake)
	s := db.NewSession()
	defer s.Close()
	// Native import's storage quota reads this table, which model fixtures omit.
	require.NoError(t, s.Sync2(&migration.Status{}))
	exporter := &user.User{Username: "writer-exporter", Email: "writer-exporter@example.com"}
	_, err = s.Insert(exporter)
	require.NoError(t, err)
	project := &models.Project{Title: "Native writer lineage"}
	require.NoError(t, models.CreateProject(s, project, exporter, true, true))
	source := &models.Task{Title: "Native writer source", ProjectID: project.ID}
	require.NoError(t, source.Create(s, exporter))
	duplicate := &models.TaskDuplicate{TaskID: source.ID}
	require.NoError(t, duplicate.Create(s, exporter))
	_, err = models.ExportUserData(s, exporter)
	require.NoError(t, err)
	export, err := models.GetUserDataExportFile(s, exporter)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	require.NoError(t, models.OpenUserDataExportFile(export))
	archive, err := io.ReadAll(export.File)
	require.NoError(t, err)
	require.NoError(t, export.File.Close())
	require.NoError(t, (&vikunjafile.FileMigrator{}).Migrate(&testuser1, bytes.NewReader(archive), int64(len(archive))))
	fresh := db.NewSession()
	defer fresh.Close()
	tasks := []*models.Task{}
	require.NoError(t, fresh.Where("title = ? AND created_by_id = ?", source.Title, testuser1.ID).OrderBy("id").Find(&tasks))
	require.Len(t, tasks, 2)
	// Preservation controls: native export/restore retains both original lineage kinds.
	token := humaTokenFor(t, &testuser1)
	for _, edge := range []struct {
		from, to   int64
		kind, role string
	}{
		{tasks[0].ID, tasks[1].ID, "copiedto", "copy"},
		{tasks[1].ID, tasks[0].ID, "copiedfrom", "source"},
	} {
		db.AssertExists(t, "task_relations", map[string]interface{}{"task_id": edge.from, "other_task_id": edge.to, "relation_kind": edge.kind}, false)
		// New-behaviour control: actual restored lineage reaches the v2 read boundary.
		assertWriterV2Relation(t, e, token, edge.from, edge.to, "lineage", edge.kind, edge.role)
	}
}

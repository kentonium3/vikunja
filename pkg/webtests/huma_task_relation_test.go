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
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskRelationV2 covers POST /tasks/{task}/relations and
// DELETE /tasks/{task}/relations/{relationKind}/{otherTask}. It drives the
// Echo+Huma stack directly (humaRequest/humaTokenFor) because the action
// sub-paths aren't modelled by webHandlerTestV2's buildURL. Coverage mirrors
// the v1 model matrix in pkg/models/task_relation_test.go.
func TestTaskRelationV2(t *testing.T) {
	t.Run("Create", func(t *testing.T) {
		t.Run("creates forward and inverse rows", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/1/relations",
				`{"other_task_id":2,"relation_kind":"subtask"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"relation_kind":"subtask"`)
			assert.Contains(t, rec.Body.String(), `"task_id":1`)
			assert.Contains(t, rec.Body.String(), `"other_task_id":2`)

			// Create must store both directions: the forward subtask and the
			// automatically derived inverse parenttask.
			db.AssertExists(t, "task_relations", map[string]interface{}{
				"task_id":       1,
				"other_task_id": 2,
				"relation_kind": models.RelationKindSubtask,
				"created_by_id": 1,
			}, false)
			db.AssertExists(t, "task_relations", map[string]interface{}{
				"task_id":       2,
				"other_task_id": 1,
				"relation_kind": models.RelationKindParenttask,
				"created_by_id": 1,
			}, false)
		})

		t.Run("path task id wins over body", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// task_id in the body is ignored; the row is created for the path task.
			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/1/relations",
				`{"task_id":999,"other_task_id":2,"relation_kind":"related"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
			db.AssertExists(t, "task_relations", map[string]interface{}{
				"task_id":       1,
				"other_task_id": 2,
				"relation_kind": models.RelationKindRelated,
			}, false)
		})

		t.Run("cycle is rejected", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// task 29 is already a subtask of task 1 (fixture); making task 1 a
			// subtask of task 29 would close the loop.
			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/29/relations",
				`{"other_task_id":1,"relation_kind":"subtask"}`, token, "")
			require.Equal(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeTaskRelationCycle))
		})

		t.Run("same task is rejected", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/1/relations",
				`{"other_task_id":1,"relation_kind":"related"}`, token, "")
			require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeRelationTasksCannotBeTheSame))
		})

		t.Run("invalid relation kind in body is rejected by the enum", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// relation_kind carries an enum constraint, so Huma rejects an unknown
			// kind with 422 before the handler runs (consistent with the delete path).
			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/1/relations",
				`{"other_task_id":2,"relation_kind":"bogus"}`, token, "")
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "body: %s", rec.Body.String())
		})

		t.Run("nonexistent base task", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/999999/relations",
				`{"other_task_id":1,"relation_kind":"subtask"}`, token, "")
			require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeTaskDoesNotExist))
		})

		t.Run("forbidden - no write on base task", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// task 15 is read-only for user1, so CanCreate (needs write on base) denies.
			rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/15/relations",
				`{"other_task_id":1,"relation_kind":"subtask"}`, token, "")
			require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		})
	})

	t.Run("Delete", func(t *testing.T) {
		t.Run("removes forward and inverse rows", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// Fixture relation 1: task 1 -subtask-> task 29, with the inverse
			// parenttask row (task 29 -> task 1).
			rec := humaRequest(t, e, http.MethodDelete, "/api/v2/tasks/1/relations/subtask/29", "", token, "")
			require.Equal(t, http.StatusNoContent, rec.Code, "body: %s", rec.Body.String())
			assert.Empty(t, rec.Body.String())

			db.AssertMissing(t, "task_relations", map[string]interface{}{
				"task_id":       1,
				"other_task_id": 29,
				"relation_kind": models.RelationKindSubtask,
			})
			db.AssertMissing(t, "task_relations", map[string]interface{}{
				"task_id":       29,
				"other_task_id": 1,
				"relation_kind": models.RelationKindParenttask,
			})
		})

		t.Run("invalid relation kind in path is rejected by the enum", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// The path param carries an enum constraint, so Huma rejects an unknown
			// kind with 422 before the handler runs.
			rec := humaRequest(t, e, http.MethodDelete, "/api/v2/tasks/1/relations/bogus/29", "", token, "")
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "body: %s", rec.Body.String())
		})

		t.Run("nonexistent relation", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			rec := humaRequest(t, e, http.MethodDelete, "/api/v2/tasks/1/relations/subtask/2", "", token, "")
			require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"code":%d`, models.ErrCodeRelationDoesNotExist))
		})

		t.Run("forbidden - no write on base task", func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			token := humaTokenFor(t, &testuser1)

			// Fixture relation 7: task 41 -subtask-> task 43, owned by user15 in
			// project 36, which user1 cannot access — CanDelete denies.
			rec := humaRequest(t, e, http.MethodDelete, "/api/v2/tasks/41/relations/subtask/43", "", token, "")
			require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		})
	})
}

func TestHumaTaskRelations_DescriptorProjection(t *testing.T) {
	e, token := wp04Fixture(t)
	s := db.NewSession()
	// Include every descriptor plus arbitrary persisted strings. These are read
	// fixtures, not a change to the writer's eleven-kind validation contract.
	kinds := []string{"subtask", "parenttask", "blocking", "blocked", "precedes", "follows", "duplicateof", "duplicates", "copiedfrom", "copiedto", "related", "historical-import-kind", "<arbitrary & kind>"}
	headers := models.RelatedTaskMap{}
	for _, kind := range kinds {
		_, err := s.Insert(&models.TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: models.RelationKind(kind), CreatedByID: 1})
		require.NoError(t, err)
		headers[models.RelationKind(kind)] = []*models.Task{{ID: 9001}}
	}
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	rec, task := readTaskJSON(t, e, token, "/api/v2/tasks/9000")
	groups := wp04Groups(t, task)
	// HTTP must reuse the complete registry descriptor mapping.
	expected, err := json.Marshal(models.GroupTaskRelations(headers))
	require.NoError(t, err)
	actual, err := json.Marshal(groups)
	require.NoError(t, err)
	assert.JSONEq(t, string(expected), string(actual))
	repeat := humaRequest(t, e, http.MethodGet, "/api/v2/tasks/9000", "", token, "")
	assert.JSONEq(t, rec.Body.String(), repeat.Body.String())
}

func TestHumaTaskRelations_Collisions(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprintf("duplicate-identical-blocked-rows=%t", duplicate), func(t *testing.T) {
			e, token := wp04Fixture(t)
			wp04Relation(t, e, token, "blocked")
			wp04Relation(t, e, token, "follows")
			if duplicate {
				s := db.NewSession()
				_, err := s.Insert(&models.TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: models.RelationKindBlocked, CreatedByID: 1})
				require.NoError(t, err)
				require.NoError(t, s.Commit())
				require.NoError(t, s.Close())
			}
			for _, path := range []string{"/api/v2/tasks/9000?", "/api/v2/projects/1/tasks?filter=id%20%3D%209000&"} {
				rec, task := readTaskJSON(t, e, token, path+"expand=relation_state")
				if items, ok := task["items"].([]any); ok {
					require.Len(t, items, 1)
					task = items[0].(map[string]any)
				}
				refs := wp04Groups(t, task)["dependency"]
				assert.Equal(t, []any{
					map[string]any{"other_task_id": float64(9001), "relation_kind": "follows", "role": "predecessor", "strength": "soft"},
					map[string]any{"other_task_id": float64(9001), "relation_kind": "blocked", "role": "prerequisite", "strength": "hard"},
				}, refs)
				wp04State(t, task, 1)
				repeat := humaRequest(t, e, http.MethodGet, path+"expand=relation_state", "", token, "")
				assert.JSONEq(t, rec.Body.String(), repeat.Body.String())
			}
			completed := humaRequest(t, e, http.MethodPatch, "/api/v2/tasks/9001", `{"done":true}`, token, "application/merge-patch+json")
			require.Equal(t, http.StatusOK, completed.Code, completed.Body.String())
			_, task := readTaskJSON(t, e, token, "/api/v2/tasks/9000?expand=relation_state")
			wp04State(t, task, 0)
			assert.Len(t, wp04Groups(t, task)["dependency"], 2)
		})
	}
}

func TestHumaTaskRelations_WriteBoundary(t *testing.T) {
	e, token := wp04Fixture(t)
	// Parent is anchored on the editable child; task 15 is readable but read-only.
	for _, body := range []string{`{"other_task_id":13,"relation_kind":"parenttask"}`, `{"other_task_id":15,"relation_kind":"bogus"}`} {
		rec := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/9000/relations", body, token, "")
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnprocessableEntity}, rec.Code)
	}
	denied := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/15/relations", `{"other_task_id":9000,"relation_kind":"parenttask"}`, token, "")
	assert.Equal(t, http.StatusForbidden, denied.Code)
	parent := humaRequest(t, e, http.MethodPost, "/api/v2/tasks/9000/relations", `{"other_task_id":15,"relation_kind":"parenttask"}`, token, "")
	require.Equal(t, http.StatusCreated, parent.Code, parent.Body.String())
	db.AssertExists(t, "task_relations", map[string]interface{}{"task_id": 9000, "other_task_id": 15, "relation_kind": "parenttask"}, false)
	for _, kind := range []string{"copiedfrom", "copiedto"} {
		wp04Relation(t, e, token, kind)
		deleted := humaRequest(t, e, http.MethodDelete, "/api/v2/tasks/9000/relations/"+kind+"/9001", "", token, "")
		require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	}
	rec, task := readTaskJSON(t, e, token, "/api/v2/tasks/9000?expand=relation_state")
	wp04Groups(t, task)
	wp04State(t, task, 0)
	// Echo the complete expanded GET into PUT, then exercise AutoPatch's GET/PUT.
	updated := humaRequest(t, e, http.MethodPut, "/api/v2/tasks/9000", rec.Body.String(), token, "")
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	assert.NotContains(t, wp04Object(t, updated), "relations")
	assert.NotContains(t, wp04Object(t, updated), "blocking_count")
	patched := humaRequest(t, e, http.MethodPatch, "/api/v2/tasks/9000", `{"title":"wp04 edited"}`, token, "application/merge-patch+json")
	require.Equal(t, http.StatusOK, patched.Code, patched.Body.String())
	assert.NotContains(t, wp04Object(t, patched), "relations")
	_, plain := readTaskJSON(t, e, token, "/api/v2/tasks/9000")
	assert.NotContains(t, plain, "blocking_count")
	_, legacy := readTaskJSON(t, e, token, "/api/v1/tasks/9000")
	assert.NotContains(t, legacy, "relations")
	assert.NotContains(t, legacy, "blocking_count")
}

func TestHumaTaskRelations_LiveSchema(t *testing.T) {
	e, token := wp04Fixture(t)
	_, spec := readTaskJSON(t, e, token, "/api/v2/openapi.json")
	paths := spec["paths"].(map[string]any)
	for _, path := range []string{"/tasks/{task}", "/projects/{project}/tasks/by-index/{index}", "/tasks", "/projects/{project}/tasks", "/projects/{project}/views/{view}/tasks"} {
		op := paths[path].(map[string]any)["get"].(map[string]any)
		var expand map[string]any
		for _, parameter := range op["parameters"].([]any) {
			param := parameter.(map[string]any)
			if param["name"] == "expand" {
				expand = param["schema"].(map[string]any)
			}
		}
		require.NotNil(t, expand)
		assert.Contains(t, expand["items"].(map[string]any)["enum"], "relation_state", path)
	}
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	resolve := func(schema map[string]any) map[string]any {
		if ref, ok := schema["$ref"].(string); ok {
			return schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		}
		return schema
	}
	for _, path := range []string{"/tasks/{task}", "/tasks"} {
		response := paths[path].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)
		schema := resolve(response["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any))
		if path == "/tasks" {
			schema = resolve(schema["properties"].(map[string]any)["items"].(map[string]any)["items"].(map[string]any))
		}
		props := schema["properties"].(map[string]any)
		assert.Contains(t, schema["required"], "relations")
		for _, field := range []string{"relations", "blocking_count", "is_blocked"} {
			property, ok := props[field].(map[string]any)
			if assert.True(t, ok, "response schema must declare %s", field) {
				assert.Equal(t, true, property["readOnly"])
				assert.NotEmpty(t, property["description"])
			}
		}
		if property, ok := props["blocking_count"].(map[string]any); ok {
			assert.Contains(t, property["description"], "number of unfinished, live, readable direct hard prerequisites")
			assert.NotContains(t, schema["required"], "blocking_count")
			assert.NotContains(t, schema["required"], "is_blocked")
		}
		if property, ok := props["relations"].(map[string]any); ok {
			groups := resolve(property)
			for _, concern := range []string{"hierarchy", "dependency", "duplication", "lineage", "association"} {
				assert.Contains(t, groups["required"], concern)
				array := groups["properties"].(map[string]any)[concern].(map[string]any)
				assert.Equal(t, "array", array["type"])
				reference := resolve(array["items"].(map[string]any))
				for _, field := range []string{"other_task_id", "relation_kind", "role"} {
					assert.Contains(t, reference["required"], field)
				}
				kind := reference["properties"].(map[string]any)["relation_kind"].(map[string]any)
				assert.Equal(t, "string", kind["type"])
				assert.NotContains(t, kind, "enum", "persisted read strings remain unrestricted")
			}
		}
	}
	bucket := paths["/projects/{project}/views/{view}/buckets/tasks"].(map[string]any)["get"].(map[string]any)
	assert.Contains(t, bucket["description"], "relation_state")
	for _, parameter := range bucket["parameters"].([]any) {
		param := parameter.(map[string]any)
		if param["name"] == "expand" {
			assert.NotContains(t, param["schema"].(map[string]any)["items"].(map[string]any)["enum"], "relation_state")
		}
	}
	// Actual live write schemas must retain every registry kind, including lineage.
	expected := []any{}
	for _, d := range models.TaskRelationKindDescriptors() {
		expected = append(expected, string(d.Kind))
	}
	create := paths["/tasks/{task}/relations"].(map[string]any)["post"].(map[string]any)
	input := resolve(create["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any))
	assert.ElementsMatch(t, expected, input["properties"].(map[string]any)["relation_kind"].(map[string]any)["enum"])
	assert.NotContains(t, input["properties"], "relations")
	assert.NotContains(t, input["properties"], "blocking_count")
	deleteOp := paths["/tasks/{task}/relations/{relationKind}/{otherTask}"].(map[string]any)["delete"].(map[string]any)
	for _, p := range deleteOp["parameters"].([]any) {
		param := p.(map[string]any)
		if param["name"] == "relationKind" {
			assert.ElementsMatch(t, expected, param["schema"].(map[string]any)["enum"])
		}
	}
	assert.Contains(t, strings.ToLower(deleteOp["description"].(string)), "read access")
}

func TestHumaTaskRelations_Visibility(t *testing.T) {
	e, token := wp04Fixture(t)
	s := db.NewSession()
	// Separate readable archived project; a completed current task still has
	// advisory prerequisites. Other rows distinguish soft, transitive and inverse.
	_, err := s.Insert(&models.Project{ID: 9000, OwnerID: 1, Title: "wp04 archived", IsArchived: true})
	require.NoError(t, err)
	// Raw insertion bypasses Project.Create's required self-ancestor row.
	_, err = s.Insert(&models.ProjectAncestor{ProjectID: 9000, AncestorID: 9000, Depth: 0})
	require.NoError(t, err)
	tasks := []*models.Task{
		{ID: 9002, Index: 9002, ProjectID: 1, Title: "wp04 deleted"},
		{ID: 9003, Index: 9003, ProjectID: 1, Title: "wp04 done", Done: true},
		{ID: 9004, Index: 9004, ProjectID: 9000, Title: "wp04 archived prerequisite"},
	}
	_, err = s.Insert(&tasks)
	require.NoError(t, err)
	// XORM ignores deleted timestamps on insert. Delete explicitly, then verify
	// with Unscoped before closing the setup transaction.
	_, err = s.ID(9002).Delete(&models.Task{})
	require.NoError(t, err)
	deleted := &models.Task{}
	found, err := s.Unscoped().ID(9002).Get(deleted)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, deleted.DeletedAt.IsZero())
	_, err = s.ID(9000).Cols("done").Update(&models.Task{Done: true})
	require.NoError(t, err)
	for _, rel := range []*models.TaskRelation{
		{TaskID: 9000, OtherTaskID: 9001, RelationKind: models.RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9002, RelationKind: models.RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9003, RelationKind: models.RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9004, RelationKind: models.RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 13, RelationKind: models.RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 1, RelationKind: models.RelationKindFollows},
		{TaskID: 9000, OtherTaskID: 3, RelationKind: models.RelationKindBlocking},
		{TaskID: 9001, OtherTaskID: 4, RelationKind: models.RelationKindBlocked},
	} {
		_, err = s.Insert(rel)
		require.NoError(t, err)
	}
	require.NoError(t, s.Commit())
	require.NoError(t, s.Close())
	// Prove the readable target succeeds while the hidden and deleted ones refuse.
	control := humaRequest(t, e, http.MethodGet, "/api/v2/tasks/9001", "", token, "")
	require.Equal(t, http.StatusOK, control.Code, control.Body.String())
	archived := humaRequest(t, e, http.MethodGet, "/api/v2/tasks/9004", "", token, "")
	require.Equal(t, http.StatusOK, archived.Code, archived.Body.String())
	for _, id := range []int{13, 9002} {
		refused := humaRequest(t, e, http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", id), "", token, "")
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, refused.Code)
	}
	for _, path := range []string{"/api/v2/tasks/9000?expand=relation_state", "/api/v2/projects/1/tasks?filter=id%20%3D%209000&expand=relation_state"} {
		_, task := readTaskJSON(t, e, token, path)
		if items, ok := task["items"].([]any); ok {
			require.Len(t, items, 1)
			task = items[0].(map[string]any)
		}
		wp04State(t, task, 2)
		groups := wp04Groups(t, task)
		refs := groups["dependency"].([]any)
		for _, ref := range refs {
			other := ref.(map[string]any)["other_task_id"]
			assert.NotEqual(t, float64(13), other)
			assert.NotEqual(t, float64(9002), other)
		}
		// Done prerequisites remain headers even though they don't count.
		assert.Contains(t, refs, map[string]any{"other_task_id": float64(9003), "relation_kind": "blocked", "role": "prerequisite", "strength": "hard"})
	}
}

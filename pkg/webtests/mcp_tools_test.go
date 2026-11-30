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
	"net/url"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/auth"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCP_Tools_TaskLifecycle(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	var task map[string]any
	toolResultJSON(t, c.callTool("tasks_create", map[string]any{
		"project":     1,
		"title":       "mcp task",
		"description": "**keep me**",
		"priority":    4,
		"hex_color":   "ff8800",
	}), &task)
	id := int64(task["id"].(float64))
	assert.Equal(t, "**keep me**", task["description"])
	require.NotContains(t, c.callTool("tasks_update", map[string]any{
		"task": id,
		"done": true,
	}), "isError")
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{"task": id}), &task)
	assert.Equal(t, true, task["done"])
	assert.Equal(t, "mcp task", task["title"])
	assert.Equal(t, "**keep me**", task["description"])
	assert.InDelta(t, 4, task["priority"], 0.001)
	assert.Equal(t, "ff8800", task["hex_color"])
	require.NotContains(t, c.callTool("tasks_update", map[string]any{
		"task": id,
		"done": false,
	}), "isError")
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{"task": id}), &task)
	assert.Equal(t, false, task["done"])
	require.NotContains(t, c.callTool("tasks_delete", map[string]any{"task": id}), "isError")
	gone := c.callTool("tasks_read", map[string]any{"task": id})
	assert.Equal(t, true, gone["isError"])
	assert.Contains(t, toolResultText(t, gone), "404")
}
func TestMCP_Tools_UpdateExchangesMarkdown(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	updated := c.callTool("tasks_update", map[string]any{
		"task":        1,
		"format":      "markdown",
		"description": "**bold** text",
	})
	require.NotContains(t, updated, "isError", toolResultText(t, updated))
	var task map[string]any
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{
		"task":   1,
		"format": "markdown",
	}), &task)
	assert.Equal(t, "**bold** text", task["description"])
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{"task": 1}), &task)
	assert.Equal(t, "<p><strong>bold</strong> text</p>", task["description"])
}
func TestMCP_Tools_UpdateWithoutFormatStoresHTMLVerbatim(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	updated := c.callTool("tasks_update", map[string]any{
		"task":        1,
		"description": "<p><em>html</em> only</p>",
	})
	require.NotContains(t, updated, "isError", toolResultText(t, updated))
	var task map[string]any
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{"task": 1}), &task)
	assert.Equal(t, "<p><em>html</em> only</p>", task["description"])
}
func TestMCP_Tools_UnchangedUpdateIsNotAnError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	args := map[string]any{
		"task":  1,
		"title": "same title",
	}
	first := c.callTool("tasks_update", args)
	require.NotContains(t, first, "isError", toolResultText(t, first))
	second := c.callTool("tasks_update", args)
	require.NotContains(t, second, "isError", toolResultText(t, second))
	assert.Contains(t, toolResultText(t, second), `"unchanged":true`)
}
func TestMCP_Tools_NullClearsAndUnsets(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	var task map[string]any
	toolResultJSON(t, c.callTool("tasks_create", map[string]any{
		"project":  1,
		"title":    "mcp due",
		"due_date": "2030-01-01T12:00:00Z",
	}), &task)
	id := int64(task["id"].(float64))
	cleared := c.callTool("tasks_update", map[string]any{
		"task":     id,
		"due_date": nil,
	})
	require.NotContains(t, cleared, "isError", toolResultText(t, cleared))
	toolResultJSON(t, c.callTool("tasks_read", map[string]any{"task": id}), &task)
	assert.NotContains(t, task["due_date"], "2030")
	listed := c.callTool("tasks_list", map[string]any{"filter": nil})
	assert.NotContains(t, listed, "isError", toolResultText(t, listed))
}
func TestMCP_Tools_NullOnAConstrainedFieldIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("tasks_update", map[string]any{
		"task":  1,
		"title": nil,
	})
	assert.Equal(t, true, res["isError"])
	text := toolResultText(t, res)
	assert.Contains(t, text, "invalid arguments")
	assert.Contains(t, text, "title")
}
func TestMCP_Tools_RecordsTokenUsagePerCall(t *testing.T) {
	config.AuditEnabled.Set(true)
	t.Cleanup(func() { config.AuditEnabled.Set(false) })
	c := newMCPClient(t, mcpFullToken)
	events.ClearDispatchedEvents()
	rec := c.post(fmt.Sprintf(`[%s,%s,%s]`,
		`{"jsonrpc":"2.0","id":200,"method":"tools/call","params":{"name":"projects_read","arguments":{"id":1}}}`,
		`{"jsonrpc":"2.0","id":201,"method":"tools/call","params":{"name":"tasks_read","arguments":{"task":1}}}`,
		`{"jsonrpc":"2.0","id":202,"method":"tools/call","params":{"name":"tasks_read","arguments":{"task":1,"expand":["reactions"]}}}`,
	))
	require.Equal(t, http.StatusOK, rec.Code, "%s", rec.Body.String())
	// One usage for the MCP request itself plus one per successful tool call; the scope-denied leg records none.
	assert.Equal(t, 3, events.CountDispatchedEvents((&models.APITokenUsedEvent{}).Name()))
}
func TestMCP_Tools_ListEnvelopeAndFilter(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	var env map[string]any
	toolResultJSON(t, c.callTool("tasks_list", map[string]any{
		"filter":   "done = false",
		"per_page": 2,
		"page":     1,
	}), &env)
	for _, k := range []string{
		"items",
		"total",
		"page",
		"per_page",
		"total_pages",
	} {
		assert.Contains(t, env, k)
	}
	assert.LessOrEqual(t, len(env["items"].([]any)), 2)
}
func TestMCP_Tools_WordConcatenatorFilterPointsToSyntax(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("tasks_list", map[string]any{
		"filter": "done = false and due_date >= 2026-01-01",
	})
	assert.Equal(t, true, res["isError"])
	text := toolResultText(t, res)
	assert.Contains(t, text, "&&")
	assert.Contains(t, text, "filter_syntax")
}
func TestMCP_Tools_CommentLifecycle(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	var comment map[string]any
	toolResultJSON(t, c.callTool("task_comments_create", map[string]any{
		"task":    1,
		"comment": "from mcp",
	}), &comment)
	assert.Equal(t, "from mcp", comment["comment"])
	assert.NotContains(t, comment["author"].(map[string]any), "email")
	id := int64(comment["id"].(float64))
	res := c.callTool("task_comments_update", map[string]any{
		"task":      1,
		"commentid": id,
		"comment":   "edited",
	})
	require.NotContains(t, res, "isError", toolResultText(t, res))
	toolResultJSON(t, c.callTool("task_comments_read", map[string]any{
		"task":      1,
		"commentid": id,
	}), &comment)
	assert.Equal(t, "edited", comment["comment"])
}
func assigneeIDs(t *testing.T, c *mcpClient) []int64 {
	t.Helper()
	var assignees []struct {
		ID int64 `json:"id"`
	}
	readAllItems(t, c.callTool("task_assignees_list", map[string]any{"task": 1}), &assignees)
	ids := make([]int64, 0, len(assignees))
	for _, a := range assignees {
		ids = append(ids, a.ID)
	}
	return ids
}
func TestMCP_Tools_AssigneeAddRemove(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	require.NotContains(t, c.callTool("task_assignees_create", map[string]any{
		"task":    1,
		"user_id": 1,
	}), "isError")
	assert.Contains(t, assigneeIDs(t, c), int64(1))
	require.NotContains(t, c.callTool("task_assignees_delete", map[string]any{
		"task": 1,
		"user": 1,
	}), "isError")
	assert.NotContains(t, assigneeIDs(t, c), int64(1))
}
func TestMCP_Tools_UsersSearchStripsEmail(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	var users []map[string]any
	readAllItems(t, c.callTool("users_search", map[string]any{"q": "user2"}), &users)
	require.NotEmpty(t, users)
	for _, u := range users {
		assert.Empty(t, u["email"])
	}
}
func TestMCP_Tools_ForbiddenIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("projects_read", map[string]any{"id": 20})
	assert.Equal(t, true, res["isError"])
	assert.Contains(t, toolResultText(t, res), "403")
}
func TestMCP_Tools_ScopeDeniedIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	// do_action checks scopes per call, so actions outside the token's scopes still fail.
	res := c.callTool("do_action", map[string]any{
		"action": "project_views_update",
		"arguments": map[string]any{
			"project": 1,
			"view":    1,
			"title":   "nope",
		},
	})
	assert.Equal(t, true, res["isError"])
	assert.Contains(t, toolResultText(t, res), "not authorized")
}
func TestMCP_Tools_ValidationIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("tasks_create", map[string]any{
		"project": 1,
		"title":   "",
	})
	assert.Equal(t, true, res["isError"])
	text := toolResultText(t, res)
	assert.Contains(t, text, "invalid arguments")
	assert.Contains(t, text, "title")
}
func TestMCP_Tools_UnknownArgumentIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("tasks_read", map[string]any{
		"task":  1,
		"bogus": true,
	})
	assert.Equal(t, true, res["isError"])
	assert.Contains(t, toolResultText(t, res), "bogus")
}
func TestMCP_Tools_CreateSchemaMarksRequired(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	resp := c.rpc("tools/list", map[string]any{})
	for _, raw := range resp["result"].(map[string]any)["tools"].([]any) {
		tl := raw.(map[string]any)
		if tl["name"] != "tasks_create" {
			continue
		}
		schema := tl["inputSchema"].(map[string]any)
		assert.ElementsMatch(t, []any{
			"project",
			"title",
		}, schema["required"])
		props := schema["properties"].(map[string]any)
		assert.NotContains(t, props, "created_by")
		assert.NotContains(t, props, "id")
		assert.NotContains(t, props, "project_id")
		assert.Contains(t, props, "due_date")
		return
	}
	t.Fatal("tasks_create not listed")
}

func TestMCP_Tools_RESTValidationIsError(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	res := c.callTool("tasks_create", map[string]any{
		"project":   1,
		"title":     "invalid color",
		"hex_color": "zzzzzz",
	})
	assert.Equal(t, true, res["isError"])
	assert.Contains(t, toolResultText(t, res), "422")
	assert.Contains(t, toolResultText(t, res), "hex_color")
}
func TestMCP_Tools_ExpandRequiresScopeOnLoopback(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	allowed := c.callTool("tasks_read", map[string]any{
		"task":   1,
		"expand": []string{"comments"},
	})
	require.NotContains(t, allowed, "isError", toolResultText(t, allowed))
	denied := c.callTool("tasks_read", map[string]any{
		"task":   1,
		"expand": []string{"reactions"},
	})
	assert.Equal(t, true, denied["isError"])
	assert.Equal(t, `401 Unauthorized — the API token lacks a scope required by this call (check route and expand scopes)`, toolResultText(t, denied))
}
func TestMCP_Tools_ProjectAndLabelLifecycle(t *testing.T) {
	for _, resource := range []string{
		"projects",
		"labels",
	} {
		t.Run(resource, func(t *testing.T) {
			c := newMCPClient(t, mcpFullToken)
			var item map[string]any
			toolResultJSON(t, c.callTool(resource+"_create", map[string]any{
				"title":     "mcp item",
				"hex_color": "ff8800",
			}), &item)
			id := item["id"]
			updated := c.callTool(resource+"_update", map[string]any{
				"id":    id,
				"title": "edited",
			})
			require.NotContains(t, updated, "isError", toolResultText(t, updated))
			toolResultJSON(t, c.callTool(resource+"_read", map[string]any{"id": id}), &item)
			assert.Equal(t, "edited", item["title"])
			assert.Equal(t, "ff8800", item["hex_color"])
			require.NotContains(t, c.callTool(resource+"_delete", map[string]any{"id": id}), "isError")
		})
	}
}

func TestMCP_Tools_LoopbackUsesTheAuthorisedToken(t *testing.T) {
	c := newMCPClient(t, mcpFullToken)
	s := db.NewSession()
	defer s.Close()
	u, err := user.GetUserByID(s, 1)
	require.NoError(t, err)
	jwt, err := auth.NewUserJWTAuthtoken(u, testSessionID(u))
	require.NoError(t, err)
	c.authorizations = []string{
		"Bearer " + jwt,
		"Bearer " + mcpFullToken,
	}
	denied := c.callTool("tasks_read", map[string]any{
		"task":   1,
		"expand": []string{"reactions"},
	})
	assert.Equal(t, true, denied["isError"])
	assert.Equal(t, `401 Unauthorized — the API token lacks a scope required by this call (check route and expand scopes)`, toolResultText(t, denied))
}

// Private rows and restored fixtures keep unrelated list counts stable.
func wp05Client(t *testing.T) *mcpClient {
	t.Helper()
	c := newMCPClient(t, mcpFullToken)
	t.Cleanup(func() { require.NoError(t, db.LoadFixtures()) })
	s := db.NewSession()
	defer s.Close()
	for _, task := range []*models.Task{
		{ID: 9500, Index: 9500, ProjectID: 1, Title: "wp05 dependant", CreatedByID: 1},
		{ID: 9501, Index: 9501, ProjectID: 1, Title: "wp05 prerequisite", CreatedByID: 1},
	} {
		_, err := s.Insert(task)
		require.NoError(t, err)
	}
	for _, kind := range []models.RelationKind{models.RelationKindBlocked, models.RelationKindFollows} {
		_, err := s.Insert(&models.TaskRelation{TaskID: 9500, OtherTaskID: 9501, RelationKind: kind, CreatedByID: 1})
		require.NoError(t, err)
	}
	require.NoError(t, s.Commit())
	return c
}

func wp05JSONField(t *testing.T, object map[string]any, key string) any {
	t.Helper()
	value, ok := object[key]
	require.True(t, ok, "missing JSON field %q", key)
	return value
}

func wp05JSONMap(t *testing.T, value any) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	require.True(t, ok, "expected JSON object, got %T", value)
	require.NotNil(t, object)
	return object
}

func wp05JSONArray(t *testing.T, value any) []any {
	t.Helper()
	items, ok := value.([]any)
	require.True(t, ok, "expected JSON array, got %T", value)
	require.NotNil(t, items)
	return items
}

func wp05JSONString(t *testing.T, value any) string {
	t.Helper()
	text, ok := value.(string)
	require.True(t, ok, "expected JSON string, got %T", value)
	return text
}

func wp05Read(t *testing.T, c *mcpClient, tool string, args map[string]any) map[string]any {
	t.Helper()
	var out map[string]any
	toolResultJSON(t, c.callTool(tool, args), &out)
	if tool == "tasks_list" {
		query := url.Values{}
		for _, key := range []string{"filter", "page", "per_page"} {
			if value, ok := args[key]; ok {
				query.Set(key, fmt.Sprint(value))
			}
		}
		direct := humaRequest(t, c.e, http.MethodGet, "/api/v2/tasks?"+query.Encode(), "", c.token, "")
		require.Equal(t, http.StatusOK, direct.Code, direct.Body.String())
		var want map[string]any
		require.NoError(t, json.Unmarshal(direct.Body.Bytes(), &want))
		for _, key := range []string{"total", "page", "per_page", "total_pages"} {
			assert.Equal(t, wp05JSONField(t, want, key), wp05JSONField(t, out, key), "pagination %s must match v2", key)
		}
		items, ok := wp05JSONField(t, out, "items").([]any)
		require.True(t, ok)
		require.Len(t, items, 1)
		return wp05JSONMap(t, items[0])
	}
	return out
}

func TestMCP_Tools_Relations_RelationProjection(t *testing.T) {
	for _, tool := range []string{"tasks_read", "tasks_list"} {
		t.Run(tool, func(t *testing.T) {
			c := wp05Client(t)
			args := map[string]any{}
			if tool == "tasks_read" {
				args["task"] = 9500
			} else {
				args["filter"] = "id = 9500"
				args["page"], args["per_page"] = 1, 1
			}
			plain := wp05Read(t, c, tool, args)
			assert.NotContains(t, plain, "blocking_count")
			assert.NotContains(t, plain, "is_blocked")
			groups, ok := wp05JSONField(t, plain, "relations").(map[string]any)
			require.True(t, ok, "the complete v2 response supplies five relation groups")
			assert.Len(t, groups, 5)
			for _, name := range []string{"hierarchy", "duplication", "lineage", "association"} {
				assert.Equal(t, []any{}, wp05JSONField(t, groups, name))
			}
			assert.ElementsMatch(t, []any{
				map[string]any{"other_task_id": float64(9501), "relation_kind": "blocked", "role": "prerequisite", "strength": "hard"},
				map[string]any{"other_task_id": float64(9501), "relation_kind": "follows", "role": "predecessor", "strength": "soft"},
			}, wp05JSONField(t, groups, "dependency"))
			args["fields"] = []string{"id", "blocking_count", "is_blocked"}
			absent := wp05Read(t, c, tool, args)
			assert.Equal(t, map[string]any{"id": float64(9500)}, absent, "projection must not fabricate unexpanded zero state")
			args["expand"] = []string{"relation_state"}
			for _, projection := range []struct {
				fields []string
				want   map[string]any
			}{
				{[]string{"id", "relations", "blocking_count", "is_blocked"}, map[string]any{"id": float64(9500), "relations": groups, "blocking_count": float64(1), "is_blocked": true}},
				{[]string{"relations"}, map[string]any{"relations": groups}},
				{[]string{"blocking_count", "is_blocked"}, map[string]any{"blocking_count": float64(1), "is_blocked": true}},
			} {
				args["fields"] = projection.fields
				assert.Equal(t, projection.want, wp05Read(t, c, tool, args))
			}
			completed := c.callTool("tasks_update", map[string]any{"task": 9501, "done": true})
			require.NotContains(t, completed, "isError", toolResultText(t, completed))
			args["fields"] = []string{"blocking_count", "is_blocked"}
			assert.Equal(t, map[string]any{"blocking_count": float64(0), "is_blocked": false}, wp05Read(t, c, tool, args))
		})
	}
}

func TestMCP_Tools_Relations_LiveSchema(t *testing.T) {
	c := wp05Client(t)
	discovered := map[string]any{}
	for _, tool := range c.listTools() {
		discovered[wp05JSONString(t, wp05JSONField(t, tool, "name"))] = tool
	}
	for _, name := range []string{"tasks_read", "tasks_list"} {
		tool := wp05JSONMap(t, wp05JSONField(t, discovered, name))
		require.NotNil(t, tool, "task read tools must remain typed")
		props := wp05JSONMap(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, tool, "inputSchema")), "properties"))
		assert.Contains(t, props, "fields")
		assert.Contains(t, props, "format")
		expand := wp05JSONMap(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, props, "expand")), "items"))
		assert.ElementsMatch(t, []any{"subtasks", "buckets", "reactions", "comments", "comment_count", "time_entries_count", "is_unread", "relation_state"}, wp05JSONField(t, expand, "enum"))
		assert.NotContains(t, tool, "outputSchema", "inherit the operation contract without a separate MCP output schema")
	}
	assert.Contains(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, discovered, "tasks_read")), "inputSchema")), "properties"), "task")
	for _, name := range []string{"filter", "page", "per_page", "sort_by", "order_by"} {
		assert.Contains(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, wp05JSONMap(t, wp05JSONField(t, discovered, "tasks_list")), "inputSchema")), "properties"), name)
	}
}

func TestMCP_Tools_Relations_ScopeRefusals(t *testing.T) {
	c := wp05Client(t)
	// Positive control on the identical task before checking each refusal.
	allowed := wp05Read(t, c, "tasks_read", map[string]any{"task": 9500, "expand": []string{"relation_state"}})
	assert.Equal(t, float64(1), wp05JSONField(t, allowed, "blocking_count")) //nolint:testifylint // JSON integer values must match exactly.
	limited := newMCPClientOn(t, c.e, mcpOnlyToken)
	assert.NotContains(t, limited.toolNames(), "tasks_read")
	denied := limited.rpc("tools/call", map[string]any{"name": "tasks_read", "arguments": map[string]any{"task": 9500, "expand": []string{"relation_state"}}})
	assert.Contains(t, denied, "error", "scope-filtered task tool must not be callable")
	for _, token := range []string{noMCPToken, humaTokenFor(t, &testuser1)} {
		refused := humaRequest(t, c.e, http.MethodPost, "/api/v2/mcp", initializeBody, token, "")
		if token == noMCPToken {
			assert.Equal(t, http.StatusForbidden, refused.Code)
		} else {
			assert.Equal(t, http.StatusUnauthorized, refused.Code)
		}
	}
}

func TestMCP_Tools_Relations_PrincipalVisibility(t *testing.T) {
	for _, principal := range []int64{1, 23} {
		t.Run(fmt.Sprintf("principal-%d", principal), func(t *testing.T) {
			c := wp05Client(t)
			s := db.NewSession()
			// User 21 owns bot 23. Its private project must never be inherited by the bot.
			for _, project := range []*models.Project{
				{ID: 9500, OwnerID: 21, Title: "wp05 owner private"},
				{ID: 9501, OwnerID: 1, Title: "wp05 archived", IsArchived: true},
			} {
				_, err := s.Insert(project)
				require.NoError(t, err)
				_, err = s.Insert(&models.ProjectAncestor{ProjectID: project.ID, AncestorID: project.ID, Depth: 0})
				require.NoError(t, err)
			}
			for _, task := range []*models.Task{
				{ID: 9502, Index: 9502, ProjectID: 9500, Title: "wp05 hidden prerequisite"},
				{ID: 9503, Index: 9503, ProjectID: 9501, Title: "wp05 archived prerequisite"},
			} {
				_, err := s.Insert(task)
				require.NoError(t, err)
			}
			for _, id := range []int64{9502, 9503} {
				_, err := s.Insert(&models.TaskRelation{TaskID: 9500, OtherTaskID: id, RelationKind: models.RelationKindBlocked})
				require.NoError(t, err)
			}
			if principal == 23 {
				for _, project := range []int64{1, 9501} {
					_, err := s.Insert(&models.ProjectUser{ProjectID: project, UserID: 23, Permission: models.PermissionRead})
					require.NoError(t, err)
				}
				botToken := &models.APIToken{Title: "wp05 bot", OwnerID: 23, ExpiresAt: time.Now().Add(time.Hour), APIPermissions: models.APIPermissions{"mcp": {"access"}, "tasks": {"read_one", "read_all"}}}
				require.NoError(t, botToken.Create(s, &user.User{ID: 21}))
				c.token = botToken.Token
			}
			require.NoError(t, s.Commit())
			require.NoError(t, s.Close())
			for _, id := range []int{9501, 9503} {
				readable := wp05Read(t, c, "tasks_read", map[string]any{"task": id, "expand": []string{"relation_state"}})
				assert.Equal(t, float64(id), wp05JSONField(t, readable, "id"), "readable hard prerequisite positive control") //nolint:testifylint // JSON integer values must match exactly.
			}
			hidden := c.callTool("tasks_read", map[string]any{"task": 9502})
			assert.Equal(t, true, wp05JSONField(t, hidden, "isError"))
			for _, tool := range []string{"tasks_read", "tasks_list"} {
				args := map[string]any{"expand": []string{"relation_state"}}
				if tool == "tasks_read" {
					args["task"] = 9500
				} else {
					args["filter"] = "id = 9500"
				}
				got := wp05Read(t, c, tool, args)
				assert.Equal(t, float64(2), wp05JSONField(t, got, "blocking_count"), "readable and archived hard prerequisites count; hidden owner-private prerequisite does not") //nolint:testifylint // JSON integer values must match exactly.
				assert.Equal(t, true, wp05JSONField(t, got, "is_blocked"))
				groups := wp05JSONMap(t, wp05JSONField(t, got, "relations"))
				for _, raw := range wp05JSONArray(t, wp05JSONField(t, groups, "dependency")) {
					assert.NotEqual(t, float64(9502), wp05JSONField(t, wp05JSONMap(t, raw), "other_task_id"))
				}
				dependencies := wp05JSONArray(t, wp05JSONField(t, groups, "dependency"))
				headers := wp05JSONMap(t, wp05JSONField(t, got, "related_tasks"))
				blockedHeaders := wp05JSONArray(t, wp05JSONField(t, headers, "blocked"))
				for _, visible := range []struct {
					id    int
					title string
				}{
					{9501, "wp05 prerequisite"},
					{9503, "wp05 archived prerequisite"},
				} {
					assert.Contains(t, dependencies, map[string]any{"other_task_id": float64(visible.id), "relation_kind": "blocked", "role": "prerequisite", "strength": "hard"})
					visibleHeaders := map[float64]map[string]any{}
					for _, raw := range blockedHeaders {
						header := wp05JSONMap(t, raw)
						visibleHeaders[wp05JSONField(t, header, "id").(float64)] = header
					}
					require.Contains(t, visibleHeaders, float64(visible.id))
					assert.Equal(t, visible.title, wp05JSONField(t, visibleHeaders[float64(visible.id)], "title"))
				}
				path := "/api/v2/tasks/9500?expand=relation_state"
				if tool == "tasks_list" {
					path = "/api/v2/tasks?filter=id%20%3D%209500&expand=relation_state"
				}
				direct := humaRequest(t, c.e, http.MethodGet, path, "", c.token, "")
				require.Equal(t, http.StatusOK, direct.Code, direct.Body.String())
				var want map[string]any
				require.NoError(t, json.Unmarshal(direct.Body.Bytes(), &want))
				if tool == "tasks_list" {
					items := wp05JSONArray(t, wp05JSONField(t, want, "items"))
					require.NotEmpty(t, items)
					want = wp05JSONMap(t, items[0])
				}
				assert.Equal(t, wp05JSONField(t, want, "relations"), wp05JSONField(t, got, "relations"))
				assert.Equal(t, wp05JSONField(t, want, "blocking_count"), wp05JSONField(t, got, "blocking_count"))
				assert.Equal(t, wp05JSONField(t, want, "is_blocked"), wp05JSONField(t, got, "is_blocked"))
			}
		})
	}
}

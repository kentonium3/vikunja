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

package models

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/user"
	"code.vikunja.io/api/pkg/web"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
	"xorm.io/xorm"
	xormlog "xorm.io/xorm/log"
)

func relationConcernsStrength(value DependencyStrength) *DependencyStrength { return &value }

func TestTaskRelationConcernsDescriptors(t *testing.T) {
	tests := []struct {
		kind               RelationKind
		concern            RelationConcern
		role               RelationRole
		strength           string
		inverse, canonical RelationKind
		reverse, picker    bool
	}{
		{RelationKindSubtask, "hierarchy", "child", "", RelationKindParenttask, RelationKindSubtask, false, true},
		{RelationKindParenttask, "hierarchy", "parent", "", RelationKindSubtask, RelationKindSubtask, true, true},
		{RelationKindBlocking, "dependency", "dependant", "hard", RelationKindBlocked, RelationKindBlocking, false, true},
		{RelationKindBlocked, "dependency", "prerequisite", "hard", RelationKindBlocking, RelationKindBlocking, true, true},
		{RelationKindPreceeds, "dependency", "successor", "soft", RelationKindFollows, RelationKindPreceeds, false, true},
		{RelationKindFollows, "dependency", "predecessor", "soft", RelationKindPreceeds, RelationKindPreceeds, true, true},
		{RelationKindDuplicateOf, "duplication", "canonical", "", RelationKindDuplicates, RelationKindDuplicateOf, false, true},
		{RelationKindDuplicates, "duplication", "duplicate", "", RelationKindDuplicateOf, RelationKindDuplicateOf, true, true},
		{RelationKindCopiedFrom, "lineage", "source", "", RelationKindCopiedTo, RelationKindCopiedFrom, false, false},
		{RelationKindCopiedTo, "lineage", "copy", "", RelationKindCopiedFrom, RelationKindCopiedFrom, true, false},
		{RelationKindRelated, "association", "related", "", RelationKindRelated, RelationKindRelated, false, true},
	}
	assert.Equal(t, RelationKindPreceeds, RelationKind("precedes"))
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			var strength *DependencyStrength
			if tt.strength != "" {
				strength = relationConcernsStrength(DependencyStrength(tt.strength))
			}
			want := RelationKindDescriptor{Kind: tt.kind, Concern: tt.concern, Role: tt.role, Strength: strength, Inverse: tt.inverse, CanonicalKind: tt.canonical, ReverseEndpoints: tt.reverse, OfferedInPicker: tt.picker}
			assert.Equal(t, want, DescribeRelationKind(tt.kind))
			assert.True(t, tt.kind.isValid(), "lineage remains writable even when absent from picker")
			assert.Equal(t, tt.inverse, getInverseRelation(tt.kind))
			assert.Equal(t, tt.kind, getInverseRelation(getInverseRelation(tt.kind)))
			from, to := int64(20), int64(3)
			if tt.reverse || tt.kind == RelationKindRelated {
				from, to = to, from
			}
			kind, gotFrom, gotTo := CanonicalRelationEdge(20, 3, tt.kind)
			assert.Equal(t, tt.canonical, kind)
			assert.Equal(t, from, gotFrom)
			assert.Equal(t, to, gotTo)
			inverseKind, inverseFrom, inverseTo := CanonicalRelationEdge(3, 20, tt.inverse)
			assert.Equal(t, kind, inverseKind)
			assert.Equal(t, gotFrom, inverseFrom)
			assert.Equal(t, gotTo, inverseTo)
		})
	}
	t.Run("fallback preserves directed identity", func(t *testing.T) {
		for _, kind := range []RelationKind{RelationKindUnknown, "future-kind", "", "BLOCKED"} {
			assert.Equal(t, RelationKindDescriptor{Kind: kind, Concern: "association", Role: "unclassified"}, DescribeRelationKind(kind))
			assert.False(t, kind.isValid())
			assert.Equal(t, RelationKindUnknown, getInverseRelation(kind))
			gotKind, from, to := CanonicalRelationEdge(20, 3, kind)
			assert.Equal(t, kind, gotKind)
			assert.Equal(t, int64(20), from)
			assert.Equal(t, int64(3), to)
		}
	})
	t.Run("stable complete accessor and isolated values", func(t *testing.T) {
		descriptors := TaskRelationKindDescriptors()
		require.Len(t, descriptors, 11)
		kinds := make([]RelationKind, 0, len(descriptors))
		for _, d := range descriptors {
			kinds = append(kinds, d.Kind)
			assert.Equal(t, DescribeRelationKind(d.Kind), d)
		}
		assert.ElementsMatch(t, []RelationKind{"subtask", "parenttask", "blocking", "blocked", "precedes", "follows", "duplicateof", "duplicates", "copiedfrom", "copiedto", "related"}, kinds)
		// The contract requires stable order, without prescribing registry declaration order.
		baseline := append([]RelationKindDescriptor(nil), descriptors...)
		for i := range baseline {
			if baseline[i].Strength != nil {
				baseline[i].Strength = relationConcernsStrength(*baseline[i].Strength)
			}
		}
		assert.Equal(t, baseline, TaskRelationKindDescriptors())
		for i := range descriptors {
			descriptors[i].Role = "corrupted"
			if descriptors[i].Strength != nil {
				*descriptors[i].Strength = "corrupted"
			}
		}
		assert.Equal(t, baseline, TaskRelationKindDescriptors())
		for _, kind := range []RelationKind{RelationKindBlocked, RelationKindFollows} {
			d := DescribeRelationKind(kind)
			require.NotNil(t, d.Strength)
			*d.Strength = "corrupted"
			assert.Equal(t, baseline, TaskRelationKindDescriptors())
			assert.NotEqual(t, DependencyStrength("corrupted"), *DescribeRelationKind(kind).Strength)
		}
	})
	t.Run("only symmetric edges normalize numerically", func(t *testing.T) {
		kind, from, to := CanonicalRelationEdge(3, 20, RelationKindRelated)
		assert.Equal(t, RelationKindRelated, kind)
		assert.Equal(t, int64(3), from)
		assert.Equal(t, int64(20), to)
		_, from, to = CanonicalRelationEdge(20, 3, RelationKindSubtask)
		assert.Equal(t, int64(20), from)
		assert.Equal(t, int64(3), to)
	})
}

func TestTaskRelationConcernsGrouping(t *testing.T) {
	t.Run("empty arrays", func(t *testing.T) {
		for _, input := range []RelatedTaskMap{nil, {}} {
			got := GroupTaskRelations(input)
			raw, err := json.Marshal(got)
			require.NoError(t, err)
			assert.JSONEq(t, `{"hierarchy":[],"dependency":[],"duplication":[],"lineage":[],"association":[]}`, string(raw))
		}
	})
	t.Run("all roles collisions and numeric order", func(t *testing.T) {
		input := RelatedTaskMap{}
		for _, kind := range []RelationKind{"subtask", "parenttask", "blocking", "blocked", "precedes", "follows", "duplicateof", "duplicates", "copiedfrom", "copiedto", "related", "zzz-future", "aaa-future", "unknown"} {
			input[kind] = []*Task{{ID: 20}, {ID: 3}, {ID: 3}}
		}
		ref := func(id int64, kind RelationKind, role RelationRole, strength string) TaskRelationReference {
			r := TaskRelationReference{OtherTaskID: id, Kind: kind, Role: role}
			if strength != "" {
				r.Strength = relationConcernsStrength(DependencyStrength(strength))
			}
			return r
		}
		want := TaskRelationConcerns{
			Hierarchy:   []TaskRelationReference{ref(3, "subtask", "child", ""), ref(20, "subtask", "child", ""), ref(3, "parenttask", "parent", ""), ref(20, "parenttask", "parent", "")},
			Dependency:  []TaskRelationReference{ref(3, "blocking", "dependant", "hard"), ref(20, "blocking", "dependant", "hard"), ref(3, "follows", "predecessor", "soft"), ref(20, "follows", "predecessor", "soft"), ref(3, "blocked", "prerequisite", "hard"), ref(20, "blocked", "prerequisite", "hard"), ref(3, "precedes", "successor", "soft"), ref(20, "precedes", "successor", "soft")},
			Duplication: []TaskRelationReference{ref(3, "duplicateof", "canonical", ""), ref(20, "duplicateof", "canonical", ""), ref(3, "duplicates", "duplicate", ""), ref(20, "duplicates", "duplicate", "")},
			Lineage:     []TaskRelationReference{ref(3, "copiedto", "copy", ""), ref(20, "copiedto", "copy", ""), ref(3, "copiedfrom", "source", ""), ref(20, "copiedfrom", "source", "")},
			Association: []TaskRelationReference{ref(3, "related", "related", ""), ref(20, "related", "related", ""), ref(3, "aaa-future", "unclassified", ""), ref(3, "unknown", "unclassified", ""), ref(3, "zzz-future", "unclassified", ""), ref(20, "aaa-future", "unclassified", ""), ref(20, "unknown", "unclassified", ""), ref(20, "zzz-future", "unclassified", "")},
		}
		for range 5 {
			assert.Equal(t, want, GroupTaskRelations(input))
		}
		for _, tasks := range input {
			assert.Equal(t, []int64{20, 3, 3}, []int64{tasks[0].ID, tasks[1].ID, tasks[2].ID}, "grouping must not mutate headers")
		}
		raw, err := json.Marshal(GroupTaskRelations(input))
		require.NoError(t, err)
		var wire map[string][]map[string]any
		require.NoError(t, json.Unmarshal(raw, &wire))
		for concern, refs := range wire {
			for _, r := range refs {
				assert.Contains(t, r, "other_task_id")
				assert.Contains(t, r, "relation_kind")
				assert.Contains(t, r, "role")
				if concern != "dependency" {
					assert.NotContains(t, r, "strength")
				}
				assert.NotContains(t, r, "related_tasks")
			}
		}
	})
	t.Run("multiple parents cycle self-link and missing inverse remain shallow", func(t *testing.T) {
		a := &Task{ID: 10, RelatedTasks: RelatedTaskMap{}}
		b := &Task{ID: 11, RelatedTasks: RelatedTaskMap{RelationKindSubtask: {a}}}
		a.RelatedTasks = RelatedTaskMap{RelationKindParenttask: {a, b, {ID: 12}}}
		got := GroupTaskRelations(a.RelatedTasks)
		require.Len(t, got.Hierarchy, 3)
		assert.Equal(t, []TaskRelationReference{{OtherTaskID: 10, Kind: "parenttask", Role: "parent"}, {OtherTaskID: 11, Kind: "parenttask", Role: "parent"}, {OtherTaskID: 12, Kind: "parenttask", Role: "parent"}}, got.Hierarchy)
		assert.Len(t, b.RelatedTasks, 1)
		assert.Len(t, a.RelatedTasks, 1)
		raw, err := json.Marshal(got)
		require.NoError(t, err, "cyclic headers must not become a second graph")
		assert.NotContains(t, string(raw), "related_tasks")
	})
}

// Each case reloads the standard fixtures and inserts only private task/relation rows.
// Existing fixture project grants/ancestor closure remain the access-policy authority.
func relationConcernsSession(t *testing.T) *xorm.Session {
	t.Helper()
	db.LoadAndAssertFixtures(t)
	s := db.NewSession()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func relationConcernsInsert(t *testing.T, s *xorm.Session, beans ...any) {
	t.Helper()
	for _, bean := range beans {
		_, err := s.Insert(bean)
		require.NoError(t, err)
	}
}

func relationConcernsRows(t *testing.T, s *xorm.Session) []TaskRelation {
	t.Helper()
	rows := []TaskRelation{}
	require.NoError(t, s.Where(builder.Gte{"task_id": 9000}).OrderBy("id").Find(&rows))
	return rows
}

func relationConcernsAssertState(t *testing.T, s *xorm.Session, a web.Auth, ids []int64, want map[int64]int64) {
	t.Helper()
	states, err := ReadTaskRelationStates(s, a, ids)
	require.NoError(t, err)
	for id, count := range want {
		assert.Equal(t, count, states[id].BlockingCount, "current task %d", id)
		assert.Equal(t, count > 0, states[id].IsBlocked(), "current task %d", id)
	}
	for id := range states {
		assert.Contains(t, ids, id, "only requested current IDs may be returned")
	}
}

func TestTaskRelationConcernsStateDirectTargets(t *testing.T) {
	s := relationConcernsSession(t)
	// 9001 is outside the returned page/search and in another readable project.
	tasks := []*Task{
		{ID: 9000, Index: 9000, ProjectID: 1, Title: "matching current task", Done: true},
		{ID: 9001, Index: 9001, ProjectID: 9, Title: "off-page prerequisite"},
		{ID: 9002, Index: 9002, ProjectID: 1, Done: true},
		{ID: 9003, Index: 9003, ProjectID: 1}, // soft-deleted below
		{ID: 9004, Index: 9004, ProjectID: 2}, // hidden from user 1
		{ID: 9005, Index: 9005, ProjectID: 1}, // soft-only target
		{ID: 9006, Index: 9006, ProjectID: 1}, // outgoing dependant
		{ID: 9007, Index: 9007, ProjectID: 1}, // transitive prerequisite of 9001
		{ID: 9008, Index: 9008, ProjectID: 1}, // only an incoming blocking row: no inverse repair
		{ID: 9009, Index: 9009, ProjectID: 1}, // no rows
		{ID: 9010, Index: 9010, ProjectID: 1}, // archived readable project's prerequisite
	}
	for _, task := range tasks {
		relationConcernsInsert(t, s, task)
	}
	// XORM ignores DeletedAt on insert; persist and verify the exclusion.
	deleted, err := s.ID(9003).Delete(&Task{})
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	var deletedTask Task
	found, err := s.Unscoped().ID(9003).Get(&deletedTask)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, deletedTask.DeletedAt.IsZero())
	// Archive an existing owned project inside this case only.
	_, err = s.ID(1).Cols("is_archived").Update(&Project{IsArchived: true})
	require.NoError(t, err)
	rows := []TaskRelation{
		{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindFollows},
		{TaskID: 9000, OtherTaskID: 9002, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9003, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9004, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 99999, RelationKind: RelationKindBlocked},
		{TaskID: 9000, OtherTaskID: 9005, RelationKind: RelationKindFollows},
		{TaskID: 9000, OtherTaskID: 9005, RelationKind: RelationKindPreceeds},
		{TaskID: 9000, OtherTaskID: 9006, RelationKind: RelationKindBlocking},
		{TaskID: 9001, OtherTaskID: 9007, RelationKind: RelationKindBlocked},
		{TaskID: 9001, OtherTaskID: 9008, RelationKind: RelationKindBlocking},
		{TaskID: 9010, OtherTaskID: 9006, RelationKind: RelationKindBlocked},
	}
	for i := range rows {
		relationConcernsInsert(t, s, &rows[i])
	}
	before := relationConcernsRows(t, s)
	relationConcernsAssertState(t, s, &user.User{ID: 1}, []int64{9000, 9008, 9009, 9010}, map[int64]int64{9000: 1, 9008: 0, 9009: 0, 9010: 1})
	// Completing the sole eligible target leaves every excluded control in place.
	_, err = s.ID(9001).Cols("done").Update(&Task{Done: true})
	require.NoError(t, err)
	relationConcernsAssertState(t, s, &user.User{ID: 1}, []int64{9000, 9008, 9009, 9010}, map[int64]int64{9000: 0, 9008: 0, 9009: 0, 9010: 1})
	assert.Equal(t, before, relationConcernsRows(t, s), "reads must not repair duplicates or missing inverses")
}

func TestTaskRelationConcernsStateDuplicateCollision(t *testing.T) {
	s := relationConcernsSession(t)
	relationConcernsInsert(t, s, &Task{ID: 9000, Index: 9000, ProjectID: 1}, &Task{ID: 9001, Index: 9001, ProjectID: 1},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindFollows})
	before := relationConcernsRows(t, s)
	current := &Task{ID: 9000, RelatedTasks: RelatedTaskMap{}}
	require.NoError(t, addRelatedTasksToTasks(s, []int64{9000}, map[int64]*Task{9000: current}, &user.User{ID: 1}))
	got := GroupTaskRelations(current.RelatedTasks)
	assert.Equal(t, []TaskRelationReference{
		{OtherTaskID: 9001, Kind: RelationKindFollows, Role: "predecessor", Strength: relationConcernsStrength("soft")},
		{OtherTaskID: 9001, Kind: RelationKindBlocked, Role: "prerequisite", Strength: relationConcernsStrength("hard")},
	}, got.Dependency)
	relationConcernsAssertState(t, s, &user.User{ID: 1}, []int64{9000}, map[int64]int64{9000: 1})
	_, err := s.ID(9001).Cols("done").Update(&Task{Done: true})
	require.NoError(t, err)
	relationConcernsAssertState(t, s, &user.User{ID: 1}, []int64{9000}, map[int64]int64{9000: 0})
	assert.Equal(t, before, relationConcernsRows(t, s))
}

func TestTaskRelationConcernsStatePrincipals(t *testing.T) {
	// API tokens reach the model as their resolved user, including bot users;
	// token validation and MCP scope enforcement belong to the route/MCP packages.
	tests := []struct {
		name                          string
		auth                          web.Auth
		controlProject, targetProject int64
		count                         int64
	}{
		{"owner", &user.User{ID: 1}, 1, 1, 2},
		{"direct grant", &user.User{ID: 1}, 1, 9, 2},
		{"team grant", &user.User{ID: 1}, 1, 6, 2},
		{"inherited team grant", &user.User{ID: 14}, 41, 42, 2},
		{"unrelated user with own readable control", &user.User{ID: 15}, 36, 2, 1},
		{"API token resolved user", &user.User{ID: 1}, 1, 9, 2},
		{"bot token resolved bot", &user.User{ID: 23, BotOwnerID: 21}, 44, 2, 1},
		{"link exact project", &LinkSharing{ID: 1, ProjectID: 1, Permission: PermissionRead}, 1, 1, 2},
		{"link other project hidden", &LinkSharing{ID: 1, ProjectID: 1, Permission: PermissionRead}, 1, 9, 1},
		{"link does not inherit descendants", &LinkSharing{ID: 9000, ProjectID: 41, Permission: PermissionRead}, 41, 42, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := relationConcernsSession(t)
			if tt.auth.GetID() == 23 {
				// The owner can see the second target; the authenticated bot cannot.
				relationConcernsInsert(t, s, &ProjectUser{UserID: 21, ProjectID: 2, Permission: PermissionRead})
			}
			relationConcernsInsert(t, s,
				&Task{ID: 9000, Index: 9000, ProjectID: tt.controlProject},
				&Task{ID: 9001, Index: 9001, ProjectID: tt.controlProject},
				&Task{ID: 9002, Index: 9002, ProjectID: tt.targetProject},
				&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
				&TaskRelation{TaskID: 9000, OtherTaskID: 9002, RelationKind: RelationKindBlocked})
			before := relationConcernsRows(t, s)
			relationConcernsAssertState(t, s, tt.auth, []int64{9000}, map[int64]int64{9000: tt.count})
			if tt.auth.GetID() == 23 {
				relationConcernsAssertState(t, s, &user.User{ID: 21}, []int64{9000}, map[int64]int64{9000: 2})
			}
			assert.Equal(t, before, relationConcernsRows(t, s))
		})
	}
}

func TestTaskRelationConcernsStateExceptionalGraphs(t *testing.T) {
	s := relationConcernsSession(t)
	relationConcernsInsert(t, s, &Task{ID: 9000, Index: 9000, ProjectID: 1}, &Task{ID: 9001, Index: 9001, ProjectID: 1},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9000, RelationKind: RelationKindBlocked},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked},
		&TaskRelation{TaskID: 9001, OtherTaskID: 9000, RelationKind: RelationKindBlocked},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindParenttask},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9000, RelationKind: RelationKindParenttask})
	before := relationConcernsRows(t, s)
	relationConcernsAssertState(t, s, &user.User{ID: 1}, []int64{9000, 9001}, map[int64]int64{9000: 2, 9001: 1})
	assert.Equal(t, before, relationConcernsRows(t, s), "self-links and cycles are read without enforcement or repair")
}

func TestTaskRelationConcernsStateEmptyAndDerived(t *testing.T) {
	// A nil session proves empty input cannot perform access resolution or SQL.
	for _, ids := range [][]int64{nil, {}} {
		states, err := ReadTaskRelationStates(nil, &user.User{ID: 1}, ids)
		require.NoError(t, err)
		assert.Empty(t, states)
	}
	for _, count := range []int64{0, 1, 2} {
		assert.Equal(t, count > 0, (TaskRelationState{BlockingCount: count}).IsBlocked())
	}
}

// TestTaskRelationConcernsDescriptorFixture publishes registry copies for frontend agreement.
// Regenerate explicitly with UPDATE_TASK_RELATION_DESCRIPTORS=1 via mage test:filter.
func TestTaskRelationConcernsDescriptorFixture(t *testing.T) {
	const path = "testdata/task_relation_descriptors.json"
	want, err := json.MarshalIndent(TaskRelationKindDescriptors(), "", "  ")
	require.NoError(t, err)
	want = append(want, '\n')
	if os.Getenv("UPDATE_TASK_RELATION_DESCRIPTORS") == "1" {
		require.NoError(t, os.WriteFile(path, want, 0o600))
	}
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "descriptor fixture differs; regenerate explicitly with UPDATE_TASK_RELATION_DESCRIPTORS=1")
}

func TestTaskRelationConcernsWritableKindAgreement(t *testing.T) {
	kinds := make([]string, 0, 11)
	for _, descriptor := range TaskRelationKindDescriptors() {
		kinds = append(kinds, string(descriptor.Kind))
	}
	assertKinds := func(t *testing.T, declared []string) {
		t.Helper()
		assert.Len(t, declared, len(kinds), "duplicate or missing enum members")
		assert.ElementsMatch(t, kinds, declared)
	}
	t.Run("create model enum tag", func(t *testing.T) {
		field, ok := reflect.TypeFor[TaskRelation]().FieldByName("RelationKind")
		require.True(t, ok)
		assertKinds(t, strings.Split(field.Tag.Get("enum"), ","))
	})
	t.Run("v2 delete anonymous input enum tag", func(t *testing.T) {
		file, err := parser.ParseFile(token.NewFileSet(), "../routes/api/v2/task_relations.go", nil, 0)
		require.NoError(t, err)
		var enum string
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "tasksRelationsDelete" {
				continue
			}
			// The route declares its input inline; inspect its tagged field rather
			// than assuming a named type or importing the routes into models.
			ast.Inspect(fn.Type.Params, func(node ast.Node) bool {
				field, ok := node.(*ast.Field)
				if !ok || field.Tag == nil {
					return true
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				require.NoError(t, err)
				if reflect.StructTag(tag).Get("path") == "relationKind" {
					enum = reflect.StructTag(tag).Get("enum")
				}
				return true
			})
		}
		require.NotEmpty(t, enum, "delete input's actual path tag must be found")
		assertKinds(t, strings.Split(enum, ","))
	})
}

func TestTaskRelationConcernsQueryCounts(t *testing.T) {
	s := relationConcernsSession(t)
	relationConcernsInsert(t, s, &Task{ID: 9000, Index: 9000, ProjectID: 1}, &Task{ID: 9001, Index: 9001, ProjectID: 1},
		&TaskRelation{TaskID: 9000, OtherTaskID: 9001, RelationKind: RelationKindBlocked})
	// Setup writes permanently disable memoization on their session. Measure a
	// fresh read session, matching the session owned by an HTTP handler.
	require.NoError(t, s.Commit())
	s = db.NewSession()
	t.Cleanup(func() { _ = s.Close() })
	var queries bytes.Buffer
	logger := s.Engine().Logger()
	t.Cleanup(func() { s.Engine().SetLogger(logger) })
	queryLogger := xormlog.NewSimpleLogger(&queries)
	queryLogger.ShowSQL(true)
	s.Engine().SetLogger(queryLogger)

	// Prove capture is active before asserting zero-query operations.
	var task Task
	found, err := s.ID(9000).Get(&task)
	require.NoError(t, err)
	require.True(t, found)
	require.Contains(t, queries.String(), "[SQL]")
	queries.Reset()
	grouped := GroupTaskRelations(RelatedTaskMap{RelationKindBlocked: {{ID: 9001}}})
	require.Len(t, grouped.Dependency, 1)
	assert.Empty(t, queries.String(), "grouping performs zero queries")
	for _, ids := range [][]int64{nil, {}} {
		states, err := ReadTaskRelationStates(s, &user.User{ID: 1}, ids)
		require.NoError(t, err)
		assert.Empty(t, states)
		assert.Empty(t, queries.String(), "empty batches perform no access lookup or aggregate")
	}

	// A cold user session can first resolve access. Count the aggregate separately;
	// on the same caller session subsequent batches must reuse memoized access.
	auth := &user.User{ID: 1}
	relationConcernsAssertState(t, s, auth, []int64{9000}, map[int64]int64{9000: 1})
	assert.Equal(t, 1, strings.Count(strings.ToUpper(queries.String()), "COUNT(DISTINCT"))
	queries.Reset()
	for _, ids := range [][]int64{{9000}, {9000, 9001}} {
		relationConcernsAssertState(t, s, auth, ids, map[int64]int64{9000: 1})
		assert.Equal(t, 1, strings.Count(queries.String(), "[SQL]"), "one query with session access already memoized")
		assert.Equal(t, 1, strings.Count(strings.ToUpper(queries.String()), "COUNT(DISTINCT"), "exactly one state aggregate")
		queries.Reset()
	}
	relationConcernsAssertState(t, s, &LinkSharing{ProjectID: 1, Permission: PermissionRead},
		[]int64{9000, 9001}, map[int64]int64{9000: 1, 9001: 0})
	assert.Equal(t, 1, strings.Count(queries.String(), "[SQL]"), "exact-project link sharing needs only the aggregate")
}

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
	"sort"

	"code.vikunja.io/api/pkg/web"
	"xorm.io/builder"
	"xorm.io/xorm"
)

// RelationConcern identifies a phase-1 relation concern.
type RelationConcern string

// RelationRole describes the other task relative to the current task.
type RelationRole string

// DependencyStrength distinguishes hard prerequisites from soft ordering.
type DependencyStrength string

// RelationKindDescriptor describes a known kind or an unclassified fallback.
type RelationKindDescriptor struct {
	Kind             RelationKind        `json:"kind" readOnly:"true" doc:"The accepted persisted relation kind."`
	Concern          RelationConcern     `json:"concern" readOnly:"true" doc:"The relation concern."`
	Role             RelationRole        `json:"role" readOnly:"true" doc:"The other task's role relative to the current task."`
	Strength         *DependencyStrength `json:"strength,omitempty" readOnly:"true" doc:"Hard prerequisite or soft ordering strength, for dependencies only."`
	Inverse          RelationKind        `json:"inverse" readOnly:"true" doc:"The kind stored on the opposite endpoint."`
	CanonicalKind    RelationKind        `json:"canonical_kind" readOnly:"true" doc:"The kind identifying the logical directed edge."`
	ReverseEndpoints bool                `json:"reverse_endpoints" readOnly:"true" doc:"Whether logical canonicalization reverses the stored endpoints."`
	OfferedInPicker  bool                `json:"offered_in_picker" readOnly:"true" doc:"Picker availability; this does not restrict accepted writes."`
}

// TaskRelationReference points to an already-readable task without embedding a graph.
type TaskRelationReference struct {
	OtherTaskID int64               `json:"other_task_id" readOnly:"true" doc:"The id of the readable other task."`
	Kind        RelationKind        `json:"relation_kind" readOnly:"true" doc:"The original persisted relation kind."`
	Role        RelationRole        `json:"role" readOnly:"true" doc:"The other task's role relative to the current task."`
	Strength    *DependencyStrength `json:"strength,omitempty" readOnly:"true" doc:"Hard prerequisite or soft ordering strength, for dependencies only."`
}

// TaskRelationConcerns groups readable references into five required arrays.
type TaskRelationConcerns struct {
	Hierarchy   []TaskRelationReference `json:"hierarchy" readOnly:"true" doc:"Parent and child references."`
	Dependency  []TaskRelationReference `json:"dependency" readOnly:"true" doc:"Hard prerequisites and dependants, and soft ordering references."`
	Duplication []TaskRelationReference `json:"duplication" readOnly:"true" doc:"Duplicate and canonical references."`
	Lineage     []TaskRelationReference `json:"lineage" readOnly:"true" doc:"Copy and source references."`
	Association []TaskRelationReference `json:"association" readOnly:"true" doc:"Related and unclassified references."`
}

// TaskRelationState counts distinct unfinished, live, readable direct prerequisites.
type TaskRelationState struct {
	BlockingCount int64 `json:"blocking_count" readOnly:"true" doc:"The count of distinct unfinished, live, readable prerequisites (hard blockers) of this task."`
}

// relationKindRegistry is the sole kind authority for writes and phase-1 reads.
// Roles describe the other task; hard prerequisites differ from soft ordering.
// Lineage remains writable even though it is not offered in the picker.
var relationKindRegistry = map[RelationKind]RelationKindDescriptor{
	RelationKindSubtask:     {Concern: "hierarchy", Role: "child", Inverse: RelationKindParenttask, CanonicalKind: RelationKindSubtask, OfferedInPicker: true},
	RelationKindParenttask:  {Concern: "hierarchy", Role: "parent", Inverse: RelationKindSubtask, CanonicalKind: RelationKindSubtask, ReverseEndpoints: true, OfferedInPicker: true},
	RelationKindBlocking:    {Concern: "dependency", Role: "dependant", Strength: dependencyStrength("hard"), Inverse: RelationKindBlocked, CanonicalKind: RelationKindBlocking, OfferedInPicker: true},
	RelationKindBlocked:     {Concern: "dependency", Role: "prerequisite", Strength: dependencyStrength("hard"), Inverse: RelationKindBlocking, CanonicalKind: RelationKindBlocking, ReverseEndpoints: true, OfferedInPicker: true},
	RelationKindPreceeds:    {Concern: "dependency", Role: "successor", Strength: dependencyStrength("soft"), Inverse: RelationKindFollows, CanonicalKind: RelationKindPreceeds, OfferedInPicker: true},
	RelationKindFollows:     {Concern: "dependency", Role: "predecessor", Strength: dependencyStrength("soft"), Inverse: RelationKindPreceeds, CanonicalKind: RelationKindPreceeds, ReverseEndpoints: true, OfferedInPicker: true},
	RelationKindDuplicateOf: {Concern: "duplication", Role: "canonical", Inverse: RelationKindDuplicates, CanonicalKind: RelationKindDuplicateOf, OfferedInPicker: true},
	RelationKindDuplicates:  {Concern: "duplication", Role: "duplicate", Inverse: RelationKindDuplicateOf, CanonicalKind: RelationKindDuplicateOf, ReverseEndpoints: true, OfferedInPicker: true},
	RelationKindCopiedFrom:  {Concern: "lineage", Role: "source", Inverse: RelationKindCopiedTo, CanonicalKind: RelationKindCopiedFrom},
	RelationKindCopiedTo:    {Concern: "lineage", Role: "copy", Inverse: RelationKindCopiedFrom, CanonicalKind: RelationKindCopiedFrom, ReverseEndpoints: true},
	RelationKindRelated:     {Concern: "association", Role: "related", Inverse: RelationKindRelated, CanonicalKind: RelationKindRelated, OfferedInPicker: true},
}

func dependencyStrength(value DependencyStrength) *DependencyStrength { return &value }

// IsBlocked derives whether a task has an unfinished hard prerequisite.
func (state TaskRelationState) IsBlocked() bool { return state.BlockingCount > 0 }

// DescribeRelationKind returns an isolated descriptor preserving the original kind.
// Unknown strings remain unclassified associations without inferred inverse direction.
func DescribeRelationKind(kind RelationKind) RelationKindDescriptor {
	d, known := relationKindRegistry[kind]
	if !known {
		return RelationKindDescriptor{Kind: kind, Concern: "association", Role: "unclassified"}
	}
	d.Kind = kind
	if d.Strength != nil {
		d.Strength = dependencyStrength(*d.Strength)
	}
	return d
}

// TaskRelationKindDescriptors returns isolated descriptors in lexical kind order.
func TaskRelationKindDescriptors() []RelationKindDescriptor {
	descriptors := make([]RelationKindDescriptor, 0, len(relationKindRegistry))
	for kind := range relationKindRegistry {
		descriptors = append(descriptors, DescribeRelationKind(kind))
	}
	sort.Slice(descriptors, func(i, j int) bool { return descriptors[i].Kind < descriptors[j].Kind })
	return descriptors
}

// CanonicalRelationEdge returns the logical kind and endpoints without changing storage.
// Only related edges normalize endpoint IDs numerically; unknown kinds stay directed.
func CanonicalRelationEdge(taskID, otherTaskID int64, kind RelationKind) (RelationKind, int64, int64) {
	d, known := relationKindRegistry[kind]
	if !known {
		return kind, taskID, otherTaskID
	}
	if d.ReverseEndpoints || (kind == RelationKindRelated && taskID > otherTaskID) {
		taskID, otherTaskID = otherTaskID, taskID
	}
	return d.CanonicalKind, taskID, otherTaskID
}

// GroupTaskRelations groups the caller's loaded readable headers without SQL.
// It deduplicates identical references, retaining distinct kinds and exceptional graphs.
func GroupTaskRelations(relatedTasks RelatedTaskMap) TaskRelationConcerns {
	groups := TaskRelationConcerns{
		Hierarchy: []TaskRelationReference{}, Dependency: []TaskRelationReference{},
		Duplication: []TaskRelationReference{}, Lineage: []TaskRelationReference{},
		Association: []TaskRelationReference{},
	}
	byConcern := map[RelationConcern]*[]TaskRelationReference{
		"hierarchy": &groups.Hierarchy, "dependency": &groups.Dependency,
		"duplication": &groups.Duplication, "lineage": &groups.Lineage,
		"association": &groups.Association,
	}
	for kind, tasks := range relatedTasks {
		d := DescribeRelationKind(kind)
		seen := make(map[int64]bool, len(tasks))
		for _, task := range tasks {
			if task == nil || seen[task.ID] {
				continue
			}
			seen[task.ID] = true
			refs := byConcern[d.Concern]
			*refs = append(*refs, TaskRelationReference{
				OtherTaskID: task.ID, Kind: kind, Role: d.Role, Strength: d.Strength,
			})
		}
	}
	for _, refs := range byConcern {
		sort.Slice(*refs, func(i, j int) bool {
			a, b := (*refs)[i], (*refs)[j]
			if a.Role != b.Role {
				return a.Role < b.Role
			}
			if a.OtherTaskID != b.OtherTaskID {
				return a.OtherTaskID < b.OtherTaskID
			}
			return a.Kind < b.Kind
		})
	}
	return groups
}

// hardPrerequisiteCond selects live, unfinished, readable direct hard prerequisites.
// Callers must alias task_relations as relation and joined tasks as prerequisite.
// Archive status and the dependant's completion do not affect prerequisite state.
func hardPrerequisiteCond(s *xorm.Session, a web.Auth) (builder.Cond, error) {
	accessible, err := accessibleProjectIDsCond(s, a, "prerequisite.project_id")
	if err != nil {
		return nil, err
	}
	return builder.And(
		builder.Eq{"relation.relation_kind": RelationKindBlocked, "prerequisite.done": false},
		taskNotDeletedCond("prerequisite"),
		accessible,
	), nil
}

// ReadTaskRelationStates uses the caller-owned session and principal for a returned task batch.
// One aggregate counts distinct direct hard prerequisites; missing rows mean zero.
// Empty batches perform no access lookup or SQL. Errors retain caller rollback ownership.
func ReadTaskRelationStates(s *xorm.Session, a web.Auth, taskIDs []int64) (map[int64]TaskRelationState, error) {
	states := make(map[int64]TaskRelationState, len(taskIDs))
	if len(taskIDs) == 0 {
		return states, nil
	}
	cond, err := hardPrerequisiteCond(s, a)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		TaskID        int64 `xorm:"task_id"`
		BlockingCount int64 `xorm:"blocking_count"`
	}
	// These fixed aliases are the contract of hardPrerequisiteCond.
	err = s.Table("task_relations").Alias("relation").
		Select("relation.task_id, COUNT(DISTINCT prerequisite.id) AS blocking_count").
		Join("INNER", []string{"tasks", "prerequisite"}, "prerequisite.id = relation.other_task_id").
		Where(builder.In("relation.task_id", taskIDs)).And(cond).
		GroupBy("relation.task_id").Find(&rows)
	if err != nil {
		return nil, err
	}
	for _, id := range taskIDs {
		states[id] = TaskRelationState{}
	}
	for _, row := range rows {
		states[row.TaskID] = TaskRelationState{BlockingCount: row.BlockingCount}
	}
	return states, nil
}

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

package apiv2

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"time"

	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/web"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/conditional"
	"xorm.io/xorm"
)

// taskReadModel adds derived fields only to covered v2 task reads. Embedded
// related headers retain models.Task's shape; writes persist only Task.
type taskReadModel struct {
	models.Task
	Relations     taskRelationConcerns `json:"relations" required:"true" readOnly:"true" doc:"Readable task references grouped by hierarchy, dependency, duplication, lineage and association."`
	BlockingCount *int64               `json:"blocking_count,omitempty" minimum:"0" readOnly:"true" doc:"The number of unfinished, live, readable direct hard prerequisites. Present only with the relation_state expansion."`
	IsBlocked     *bool                `json:"is_blocked,omitempty" readOnly:"true" doc:"Whether this task has unfinished hard prerequisites. Advisory; present only with the relation_state expansion."`
}

// taskRelationConcerns declares required response fields in an API whose shared
// model fields default to optional.
type taskRelationConcerns models.TaskRelationConcerns

func (taskRelationConcerns) Schema(r huma.Registry) *huma.Schema {
	schema := huma.SchemaFromType(r, reflect.TypeFor[models.TaskRelationConcerns]())
	schema.Required = []string{"hierarchy", "dependency", "duplication", "lineage", "association"}
	for _, name := range schema.Required {
		array := schema.Properties[name]
		array.Nullable = false
		reference := r.SchemaFromRef(array.Items.Ref)
		reference.Required = []string{"other_task_id", "relation_kind", "role"}
		reference.Properties["role"].Enum = []any{"child", "parent", "dependant", "prerequisite", "successor", "predecessor", "canonical", "duplicate", "source", "copy", "related", "unclassified"}
		reference.Properties["strength"].Enum = []any{"hard", "soft"}
	}
	return schema
}

// TaskReadFields allows Huma to reflect the embedded read projection.
type TaskReadFields = taskReadModel

func wantsRelationState(expand []string) bool {
	return slices.Contains(expand, "relation_state")
}

func projectTask(task *models.Task, states map[int64]models.TaskRelationState) taskReadModel {
	projected := taskReadModel{Task: *task, Relations: taskRelationConcerns(models.GroupTaskRelations(task.RelatedTasks))}
	if states != nil {
		state := states[task.ID]
		blocked := state.IsBlocked()
		projected.BlockingCount = &state.BlockingCount
		projected.IsBlocked = &blocked
	}
	return projected
}

func projectTasks(tasks []*models.Task, states map[int64]models.TaskRelationState) []taskReadModel {
	projected := make([]taskReadModel, 0, len(tasks))
	for _, task := range tasks {
		projected = append(projected, projectTask(task, states))
	}
	return projected
}

// Embedding delegates permissions and all other CObject operations unchanged.
// State is captured before DoReadOne commits/closes its session, including when
// ReadOne resolves a project/index address to a numeric task ID.
type taskReadAdapter struct {
	*models.Task
	loadState bool
	states    map[int64]models.TaskRelationState
}

func (r *taskReadAdapter) ReadOne(s *xorm.Session, a web.Auth) (err error) {
	if err = r.Task.ReadOne(s, a); err != nil {
		return err
	}
	if r.loadState {
		r.states, err = models.ReadTaskRelationStates(s, a, []int64{r.ID})
	}
	return err
}

type taskCollectionReadAdapter struct {
	*models.TaskCollection
	loadState bool
	states    map[int64]models.TaskRelationState
}

func (r *taskCollectionReadAdapter) ReadAll(s *xorm.Session, a web.Auth, search string, page, perPage int) (result any, count int, total int64, err error) {
	result, count, total, err = r.TaskCollection.ReadAll(s, a, search, page, perPage)
	if err != nil || !r.loadState {
		return
	}
	tasks, ok := result.([]*models.Task)
	if !ok {
		return nil, 0, 0, fmt.Errorf("taskCollection.ReadAll returned unexpected type %T (expected []*models.Task)", result)
	}
	ids := make([]int64, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	r.states, err = models.ReadTaskRelationStates(s, a, ids)
	return
}

func conditionalTaskReadResponse(p *conditional.Params, body *taskReadOneBody, permission int) (*singleReadBody[taskReadOneBody], error) {
	// Include the stored rule as well as Updated: recurrence text is part of
	// this representation even when two writes share a timestamp.
	token := fmt.Sprintf("%d-%d-rule-%x", body.Updated.UnixNano(), permission, sha256.Sum256([]byte(body.Repeats)))
	params := *p
	if body.BlockingCount != nil {
		token += fmt.Sprintf("-relation_state-%d-%t", *body.BlockingCount, *body.IsBlocked)
		// The task timestamp cannot establish freshness of derived state. Copy
		// params so expanded reads ignore IMS without altering other preconditions.
		params.IfModifiedSince = time.Time{}
	}
	if err := params.PreconditionFailed(token, body.Updated); err != nil {
		return nil, err
	}
	return &singleReadBody[taskReadOneBody]{ETag: `"` + token + `"`, Body: body}, nil
}

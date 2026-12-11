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
	"testing"
	"time"

	"code.vikunja.io/api/pkg/models"
)

// Risk: the ETag hashes the render, so unordered relations flip it without an edit (#4680).
func TestTaskETagStableWithSeveralRelationKinds(t *testing.T) {
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	task := &models.Task{
		ID: 1, UID: "task-1", Title: "t", Created: ts, Updated: ts,
		RelatedTasks: models.RelatedTaskMap{
			models.RelationKindParenttask: {{UID: "parent-1"}},
			models.RelationKindSubtask:    {{UID: "child-b"}, {UID: "child-a"}},
		},
	}
	want := TaskETag(task)
	for range 50 {
		if got := TaskETag(task); got != want {
			t.Fatalf("ETag changed without an edit: %s then %s", want, got)
		}
	}
}

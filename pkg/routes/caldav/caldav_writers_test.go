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

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
)

// Option A writer inventory (shared writers retain the accepted check-to-commit
// race; these tests do not claim a fence around web/v2):
// tasks/bulk_task/kanban_task_bucket/project_duplicate: fields, recurrence, copies.
// label/label_task: titles, deletion, replacement and bulk associations.
// task_relation: reciprocal/import edges; partner UID/project/trash changes.
// project_users/project_team/team_members/teams/project: ACL and wrapper title.
// favorites/saved_filters/task_assignees/task_collection: URL membership.
// task_trash/project_trash: restore/purge and URL existence.
// listeners: deferred Updated events; timestamps alone are not served hash input.
// Only CalDAV mutations join RunCalDAVMutation. Shared-entity commits preceding
// its authoritative render are observed; a shared commit after comparison can race.

// Read through the production resource adapter after every committed writer.
// This constrains the served validator, rather than only model persistence.
func writerResourceSnapshot(t *testing.T) (content, etag string) {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	resource, err := storageFor(caldavFilterUser, 36).persistedResource(s, 40)
	require.NoError(t, err)
	return resource.GetContent(), resource.CalculateEtag()
}

func commitRepresentationWriter(t *testing.T, write func(*xorm.Session)) {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	defer events.CleanupPending(s)
	write(s)
	require.NoError(t, s.Commit())
}

func TestRepresentationWritersPersistedProjectTitle(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	before, beforeTag := writerResourceSnapshot(t)
	commitRepresentationWriter(t, func(s *xorm.Session) {
		project := &models.Project{ID: 36, Title: "changed & escaped wrapper"}
		can, err := project.CanUpdate(s, caldavFilterUser)
		require.NoError(t, err)
		require.True(t, can)
		require.NoError(t, project.Update(s, caldavFilterUser))
	})
	after, afterTag := writerResourceSnapshot(t)
	assert.Contains(t, after, "changed & escaped wrapper")
	assert.NotEqual(t, before, after)
	assert.NotEqual(t, beforeTag, afterTag, "project-title writer must change the rendered resource ETag")
}

func TestRepresentationWritersLabel(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	before, beforeTag := writerResourceSnapshot(t)
	label := &models.Label{Title: "new category"}
	commitRepresentationWriter(t, func(s *xorm.Session) {
		require.NoError(t, label.Create(s, caldavFilterUser))
		association := &models.LabelTask{TaskID: 40, LabelID: label.ID}
		require.NoError(t, association.Create(s, caldavFilterUser))
	})
	associated, associatedTag := writerResourceSnapshot(t)
	assert.Contains(t, associated, "new category")
	assert.NotEqual(t, before, associated)
	assert.NotEqual(t, beforeTag, associatedTag, "label-association writer must change the rendered resource ETag")

	commitRepresentationWriter(t, func(s *xorm.Session) {
		label.Title = "changed category"
		require.NoError(t, label.Update(s, caldavFilterUser))
	})
	renamed, renamedTag := writerResourceSnapshot(t)
	assert.Contains(t, renamed, "changed category")
	assert.NotContains(t, renamed, "new category")
	assert.NotEqual(t, associated, renamed)
	assert.NotEqual(t, associatedTag, renamedTag, "label-title writer must change the rendered resource ETag")
}

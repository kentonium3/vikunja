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

package kaneo

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/files"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/user"
	"github.com/kentonium3/rrule-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKaneoMigrate(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	m := Migrator{URL: fixtureServer(t).URL, Token: "key"}
	require.NoError(t, m.Migrate(&user.User{ID: 1}))
	db.AssertExists(t, "projects", map[string]any{"title": "Archive", "is_archived": true}, false)
	db.AssertExists(t, "tasks", map[string]any{"title": "weekly 1", "done": true}, false)
	db.AssertExists(t, "task_comments", map[string]any{"comment": "<p><em>Original author: Alice</em></p>\n<p>A <strong>markdown</strong> comment</p>"}, false)
	s := db.NewSession()
	defer s.Close()
	stored := &files.File{}
	found, err := s.Where("name = ? AND created_by_id = ?", "fixture.pdf", 1).Get(stored)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, stored.LoadFileByID())
	t.Cleanup(func() { _ = stored.File.Close() })
	content, err := io.ReadAll(stored.File)
	require.NoError(t, err)
	require.Equal(t, "%PDF-document", string(content))
	var project models.Project
	found, err = s.Where("title = ?", "Website").Get(&project)
	require.NoError(t, err)
	require.True(t, found)
	var view models.ProjectView
	found, err = s.Where("project_id = ? AND view_kind = ?", project.ID, models.ProjectViewKindKanban).Get(&view)
	require.NoError(t, err)
	require.True(t, found)
	db.AssertExists(t, "buckets", map[string]any{"id": view.DoneBucketID, "project_view_id": view.ID, "title": "Done"}, false)
	var kinds []models.ProjectViewKind
	require.NoError(t, s.Table("project_views").Where("project_id = ?", project.ID).OrderBy("position").Cols("view_kind").Find(&kinds))
	require.Equal(t, []models.ProjectViewKind{models.ProjectViewKindList, models.ProjectViewKindGantt, models.ProjectViewKindTable, models.ProjectViewKindKanban}, kinds)
	var parent, child models.Task
	for title, task := range map[string]*models.Task{"Parent task": &parent, "Child task": &child} {
		found, err = s.Where("title = ? AND project_id = ?", title, project.ID).Get(task)
		require.NoError(t, err)
		require.True(t, found)
	}
	db.AssertExists(t, "task_relations", map[string]any{"task_id": child.ID, "other_task_id": parent.ID, "relation_kind": "parenttask"}, false)
	db.AssertExists(t, "label_tasks", map[string]any{"task_id": parent.ID}, false)
}

// TestKaneoMigrateUsesOwnerZone goes through Migrate: a stored New York owner on a UTC server. The monthly
// task is due 2031-02-01T01:00:00Z, which is January 31 at 20:00 in New York, so it must keep landing on
// the month's last day. Reading the due day in the server zone would give the first of the month and no
// clamping. The unsupported monthly interval 2 is imported without recurrence.
func TestKaneoMigrateUsesOwnerZone(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	config.ServiceTimeZone.Set("UTC")
	t.Cleanup(func() { config.ServiceTimeZone.Set("GMT") })

	s := db.NewSession()
	defer s.Close()
	_, err := s.ID(1).Cols("timezone").Update(&user.User{Timezone: "America/New_York"})
	require.NoError(t, err)
	require.NoError(t, s.Commit())

	upstream := fixtureServer(t)
	const original = `"dueDate": "2027-01-02T09:00:00.000Z"`
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream.URL+r.URL.RequestURI(), nil) //nolint:gosec // Local fixture server.
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // Local fixture server.
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		text := string(body)
		if at := strings.Index(text, `"title": "monthly 1"`); at >= 0 {
			head, tail, _ := strings.Cut(text[at:], original)
			text = text[:at] + head + `"dueDate": "2031-02-01T01:00:00.000Z"` + tail
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(proxy.Close)

	m := Migrator{URL: proxy.URL, Token: "key"}
	require.NoError(t, m.Migrate(&user.User{ID: 1}))

	monthly := &models.Task{}
	found, err := s.Where("title = ?", "monthly 1").Get(monthly)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1", monthly.Repeats)

	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	opt, err := rrule.StrToROption(monthly.Repeats)
	require.NoError(t, err)
	opt.Dtstart = monthly.DueDate.In(ny)
	rule, err := rrule.NewRRule(*opt)
	require.NoError(t, err)
	next := rule.After(monthly.DueDate, false).In(ny)
	require.Equal(t, time.Date(2031, time.February, 28, 20, 0, 0, 0, ny), next)

	unsupported := &models.Task{}
	found, err = s.Where("title = ?", "monthly 2").Get(unsupported)
	require.NoError(t, err)
	require.True(t, found)
	require.Empty(t, unsupported.Repeats)
}

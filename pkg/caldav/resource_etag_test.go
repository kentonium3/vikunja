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
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/require"
)

func assertResourceDigest(t *testing.T, project *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) Resource {
	t.Helper()
	content := GetCaldavTodosForTasks(project, []*models.TaskWithComments{task})
	resource := DeriveResource(project, task)
	require.Equal(t, content, resource.Content())
	require.Equal(t, int64(len([]byte(content))), resource.Size())
	require.Equal(t, fmt.Sprintf("\"caldav-v1-%x\"", sha256.Sum256([]byte(content))), resource.ETag())
	require.Regexp(t, `^"caldav-v1-[0-9a-f]{64}"$`, resource.ETag())
	return resource
}

func TestStrongETagCompleteResource(t *testing.T) {
	project, task := resourceFixture()
	resource := assertResourceDigest(t, project, task)
	content := resource.Content()
	require.True(t, strings.HasPrefix(content, "BEGIN:VCALENDAR\n"))
	require.True(t, strings.HasSuffix(content, "END:VTODO\nEND:VCALENDAR"))
	require.Contains(t, content, "X-WR-CALNAME:Équipe\\, planning\\; \\\\ calendrier\\n"+string(rune(0x9031))+"\n")
	require.Contains(t, content, "SUMMARY:Café\\, review\\; \\\\ notes\\n"+string(rune(0x6b21))+"\n")
	require.Contains(t, content, "BEGIN:VTODO\nUID:resource-"+string(rune(0x9031))+"\n")
	require.NotContains(t, content, "\r")
	require.Greater(t, resource.Size(), int64(utf8.RuneCountInString(content)))
	require.Equal(t, resource, DeriveResource(project, task))

	task.Title = "B: changed in the same second"
	changed := assertResourceDigest(t, project, task)
	require.NotEqual(t, content, changed.Content())
	require.NotEqual(t, resource.ETag(), changed.ETag())
	require.Equal(t, content, resource.Content(), "a derived resource is detached from its inputs")
	_, original := resourceFixture()
	task.Title = original.Title
	require.Equal(t, resource, assertResourceDigest(t, project, task), "A-to-B-to-A restores the original tag")
	t.Log("D: independent SHA-256 of complete production renderer bytes; no HTTP integration claim")
}

func TestStrongETagServedDependencies(t *testing.T) {
	cases := []struct {
		name   string
		change func(*models.ProjectWithTasksAndBuckets, *models.TaskWithComments)
	}{
		{
			name: "category title",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Labels[0].Title += " changed"
			},
		},
		{
			name: "absolute alarm time",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Reminders[0].Reminder = task.Reminders[0].Reminder.Add(time.Minute)
			},
		},
		{
			name: "relative alarm duration",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Reminders[2].RelativePeriod--
			},
		},
		{
			name: "relative alarm anchor",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Reminders[2].RelativeTo = models.ReminderRelationEndDate
			},
		},
		{
			name: "alarm description",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Title += " alarm description"
			},
		},
		{
			name: "relation UID",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.RelatedTasks[models.RelationKindParenttask][0].UID += " changed"
			},
		},
		{
			name: "relation kind",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				parent := task.RelatedTasks[models.RelationKindParenttask][0]
				task.RelatedTasks[models.RelationKindSubtask] = append(task.RelatedTasks[models.RelationKindSubtask], parent)
				task.RelatedTasks[models.RelationKindParenttask] = task.RelatedTasks[models.RelationKindParenttask][1:]
			},
		},
		{
			name: "recurrence",
			change: func(_ *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) {
				task.Repeats = "FREQ=WEEKLY;BYDAY=MO"
			},
		},
		{
			name: "collection title",
			change: func(project *models.ProjectWithTasksAndBuckets, _ *models.TaskWithComments) {
				project.Title += "; changed"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project, task := resourceFixture()
			before := assertResourceDigest(t, project, task)
			created, updated := task.Created, task.Updated
			tc.change(project, task)
			after := assertResourceDigest(t, project, task)
			require.Equal(t, created, task.Created)
			require.Equal(t, updated, task.Updated)
			require.NotEqual(t, before.Content(), after.Content())
			require.NotEqual(t, before.ETag(), after.ETag())
			if tc.name == "alarm description" {
				require.Contains(t, after.Content(), "DESCRIPTION:Café\\, review\\; \\\\ notes\\n"+string(rune(0x6b21))+" alarm description")
			}
		})
	}
}

func TestStrongETagResourceOrder(t *testing.T) {
	project, task := resourceFixture()
	before := assertResourceDigest(t, project, task)
	rng := rand.New(rand.NewPCG(109, 3)) //nolint:gosec // G404: Fixed-seed fixture shuffling makes tests reproducible; no security-sensitive randomness.
	for range 100 {
		rng.Shuffle(len(task.Labels), func(i, j int) { task.Labels[i], task.Labels[j] = task.Labels[j], task.Labels[i] })
		rng.Shuffle(len(task.Reminders), func(i, j int) { task.Reminders[i], task.Reminders[j] = task.Reminders[j], task.Reminders[i] })
		for _, related := range task.RelatedTasks {
			rng.Shuffle(len(related), func(i, j int) { related[i], related[j] = related[j], related[i] })
		}
		require.Equal(t, before, assertResourceDigest(t, project, task))
	}
}

func TestStrongETagUnservedValues(t *testing.T) {
	project, task := resourceFixture()
	before := assertResourceDigest(t, project, task)
	task.HexColor = "ff0000"
	project.HexColor = "00ff00"
	task.Labels[0].HexColor = "0000ff"
	task.Reminders[0].ID++
	task.RelatedTasks[models.RelationKindParenttask][0].Title = "not served"
	require.Equal(t, before, assertResourceDigest(t, project, task))
}

func TestResourceOrderCollectionCompatibility(t *testing.T) {
	project, first := resourceFixture()
	_, second := resourceFixture()
	second.UID = "second"
	content := GetCaldavTodosForTasks(project, []*models.TaskWithComments{first, second})
	require.Equal(t, 1, strings.Count(content, "BEGIN:VCALENDAR"))
	require.Equal(t, 2, strings.Count(content, "BEGIN:VTODO"))
	require.Less(t, strings.Index(content, "UID:resource-"+string(rune(0x9031))), strings.Index(content, "UID:second"))
	empty := GetCaldavTodosForTasks(project, nil)
	require.Contains(t, empty, "BEGIN:VCALENDAR")
	require.Contains(t, empty, "END:VCALENDAR")
	require.NotContains(t, empty, "BEGIN:VTODO")
}

func TestStrongETagLargeResource(t *testing.T) {
	project, task := resourceFixture()
	task.Title = strings.Repeat(string(rune(0x9031))+"; café, ", 10_000)
	started := time.Now()
	resource := assertResourceDigest(t, project, task)
	t.Logf("D: representative large resource: %d bytes; render, derivation and independent digest: %s", resource.Size(), time.Since(started))
}

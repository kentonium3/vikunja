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
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/require"
)

func resourceFixture() (*models.ProjectWithTasksAndBuckets, *models.TaskWithComments) {
	stamp := time.Unix(1_700_000_000, 0).UTC()
	project := &models.ProjectWithTasksAndBuckets{}
	project.Title = "Équipe, planning; \\ calendrier\n" + string(rune(0x9031))
	task := &models.TaskWithComments{}
	task.UID = "resource-" + string(rune(0x9031))
	task.Title = "Café, review; \\ notes\n" + string(rune(0x6b21))
	task.Description = "<p>Résumé, <strong>important</strong></p>"
	task.Created = stamp
	task.Updated = stamp
	task.StartDate = stamp
	task.EndDate = stamp.Add(time.Hour)
	task.Repeats = "FREQ=DAILY;INTERVAL=2"
	task.Labels = []*models.Label{
		{Title: string(rune(0x9031)) + ", label"},
		{Title: "alpha; label"},
		{Title: "alpha; label"},
		{Title: "Équipe"},
	}
	task.Reminders = []*models.TaskReminder{
		{Reminder: stamp.Add(time.Hour)},
		{Reminder: stamp.Add(2 * time.Hour)},
		{
			RelativeTo:     models.ReminderRelationStartDate,
			RelativePeriod: -60,
		},
		{
			RelativeTo:     models.ReminderRelationStartDate,
			RelativePeriod: -120,
		},
		{
			RelativeTo:     models.ReminderRelationDueDate,
			RelativePeriod: -60,
		},
		{
			RelativeTo:     models.ReminderRelationEndDate,
			RelativePeriod: -60,
		},
	}
	task.RelatedTasks = models.RelatedTaskMap{
		models.RelationKindParenttask: {
			{UID: "parent-" + string(rune(0x9031))},
			{UID: "parent,a"},
			{UID: "parent,a"},
		},
		models.RelationKindSubtask: {
			{UID: "child;z"},
			{UID: "child\\a"},
		},
	}
	return project, task
}

func TestResourceOrderRendererPermutations(t *testing.T) {
	project, task := resourceFixture()
	rng := rand.New(rand.NewPCG(109, 3)) //nolint:gosec // G404: Fixed-seed fixture shuffling makes tests reproducible; no security-sensitive randomness.
	baseline := GetCaldavTodosForTasks(project, []*models.TaskWithComments{task})
	representations := map[string]bool{baseline: true}
	for i := range 100 {
		rng.Shuffle(len(task.Labels), func(i, j int) { task.Labels[i], task.Labels[j] = task.Labels[j], task.Labels[i] })
		rng.Shuffle(len(task.Reminders), func(i, j int) { task.Reminders[i], task.Reminders[j] = task.Reminders[j], task.Reminders[i] })
		for _, related := range task.RelatedTasks {
			rng.Shuffle(len(related), func(i, j int) { related[i], related[j] = related[j], related[i] })
		}
		before, err := json.Marshal(task)
		require.NoError(t, err)
		content := GetCaldavTodosForTasks(project, []*models.TaskWithComments{task})
		representations[content] = true
		after, err := json.Marshal(task)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after), "input mutation at permutation %d", i)
		representations[GetCaldavTodosForTasks(project, []*models.TaskWithComments{task})] = true
	}
	t.Log("R: seed PCG(109,3); 100 permutations plus repeated unchanged renders; in-memory hydrated fixture")
	require.Len(t, representations, 1, "unchanged projected sets must produce exactly one representation")
	require.Equal(t, 2, strings.Count(baseline, "alpha\\; label"), "duplicate categories survive")
	require.Equal(t, 2, strings.Count(baseline, "RELATED-TO;RELTYPE=PARENT:parent\\,a"))
	require.Equal(t, 6, strings.Count(baseline, "BEGIN:VALARM"), "equal rendered triggers survive")
}

func TestResourceOrderAlarmRenderedTieBreakers(t *testing.T) {
	stamp := time.Unix(1_700_000_000, 0).UTC()
	alarms := []Alarm{
		{
			Time:        stamp,
			Description: string(rune(0x9031)) + "; second",
		},
		{
			Time:        stamp,
			Description: "alpha, first",
		},
		{
			Time:        stamp,
			Description: "alpha, first",
		},
		{
			RelativeTo:  models.ReminderRelationStartDate,
			Duration:    -time.Minute,
			Description: "fallback",
		},
		{
			RelativeTo: models.ReminderRelationStartDate,
			Duration:   -time.Minute,
		},
	}
	rng := rand.New(rand.NewPCG(109, 4)) //nolint:gosec // G404: Fixed-seed fixture shuffling makes tests reproducible; no security-sensitive randomness.
	representations := make(map[string]bool)
	for range 100 {
		rng.Shuffle(len(alarms), func(i, j int) { alarms[i], alarms[j] = alarms[j], alarms[i] })
		projected := append([]Alarm(nil), alarms...)
		var b strings.Builder
		writeAlarms(&b, canonicalAlarms(projected, "fallback"), "fallback")
		representations[b.String()] = true
		require.Equal(t, 5, strings.Count(b.String(), "BEGIN:VALARM"))
		require.Equal(t, 2, strings.Count(b.String(), "DESCRIPTION:alpha\\, first"))
		require.Equal(t, 2, strings.Count(b.String(), "DESCRIPTION:fallback"))
	}
	require.Len(t, representations, 1, "equal triggers use the emitted description as a tie-breaker")
}

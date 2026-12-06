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

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/user"
	"github.com/kentonium3/rrule-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKaneoConvert(t *testing.T) {
	c := testClient(t, fixtureServer(t))
	ws, err := fetchAll(t.Context(), c)
	require.NoError(t, err)
	archive := ws[0].Projects[1].Tasks[0]
	ws[0].Projects[0].Relations = append(ws[0].Projects[0].Relations, relation{SourceTaskID: "akxxe136l5wlzsd9cdyow77h", TargetTaskID: archive.ID, RelationType: "related"})
	ps, err := convert(ws, c, testSpool(t), unlimitedStorage, time.UTC)
	require.NoError(t, err)
	require.Len(t, ps, 4)
	require.Equal(t, "Studio", ps[3].Title)
	parent, board, archived := ps[0], ps[1], ps[2]
	require.Equal(t, "Acme", parent.Title)
	require.Equal(t, parent.ID, *board.ParentProjectID)
	require.Len(t, board.Buckets, 4)
	require.Equal(t, "To Do", board.Buckets[0].Title)
	tasks := map[string]*models.TaskWithComments{}
	for _, task := range board.Tasks {
		tasks[task.Title] = task
	}
	pt := tasks["Parent task"]
	require.EqualValues(t, 3, pt.Priority)
	require.EqualValues(t, 4, tasks["Child task"].Priority)
	require.EqualValues(t, 2, tasks["weekly 2"].Priority)
	require.EqualValues(t, 1, tasks["daily 3"].Priority)
	require.Zero(t, tasks["Done task"].Priority)
	require.Equal(t, "2026-12-24", pt.DueDate.Format("2006-01-02"))
	require.Equal(t, "2026-12-01", pt.StartDate.Format("2006-01-02"))
	require.True(t, tasks["Done task"].Done)
	require.False(t, tasks["weekly 2"].Done)
	require.Equal(t, board.Buckets[3].ID, tasks["Done task"].BucketID)
	require.Contains(t, pt.Description, "https://example.com/spec")
	require.Contains(t, pt.Description, "Release")
	require.Contains(t, pt.Description, "Winter")
	require.Equal(t, archived.Tasks[0].Labels[0].Title, pt.Labels[0].Title)
	require.Equal(t, pt.ID, tasks["Done task"].RelatedTasks[models.RelationKindBlocking][0].ID)
	require.Len(t, pt.RelatedTasks[models.RelationKindRelated], 2)
	require.Equal(t, archived.Tasks[0].ID, pt.RelatedTasks[models.RelationKindRelated][1].ID)
	require.Equal(t, "FREQ=DAILY;INTERVAL=3", tasks["daily 3"].Repeats)
	require.Equal(t, "FREQ=WEEKLY;INTERVAL=2", tasks["weekly 2"].Repeats)
	require.Equal(t, "FREQ=MONTHLY;INTERVAL=1", tasks["monthly 1"].Repeats)
	for _, name := range []string{"weekly 1", "monthly 2", "yearly 1"} {
		require.Empty(t, tasks[name].Repeats, name)
	}
}

func TestKaneoRepeat(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	// nextAfter expands the rule from its anchor and returns the first occurrence after it.
	nextAfter := func(t *testing.T, rule string, due time.Time, loc *time.Location) time.Time {
		t.Helper()
		opt, err := rrule.StrToROption(rule)
		require.NoError(t, err)
		opt.Dtstart = due.In(loc)
		r, err := rrule.NewRRule(*opt)
		require.NoError(t, err)
		return r.After(due, false)
	}

	t.Run("daily and weekly intervals", func(t *testing.T) {
		require.Equal(t, "FREQ=DAILY;INTERVAL=3", repeat(recurrence{Frequency: "daily", Interval: 3}, time.Time{}, time.UTC))
		require.Equal(t, "FREQ=WEEKLY;INTERVAL=2", repeat(recurrence{Frequency: "weekly", Interval: 2}, time.Time{}, time.UTC))
		require.Equal(t, "FREQ=DAILY;INTERVAL=99", repeat(recurrence{Frequency: "daily", Interval: 99}, time.Time{}, time.UTC))
	})
	t.Run("unsupported inputs import without recurrence", func(t *testing.T) {
		for name, r := range map[string]recurrence{
			"weekday list":  {Frequency: "weekly", Interval: 1, Weekdays: []int{1}},
			"monthly 2":     {Frequency: "monthly", Interval: 2},
			"yearly":        {Frequency: "yearly", Interval: 1},
			"zero":          {Frequency: "daily", Interval: 0},
			"out of range":  {Frequency: "daily", Interval: 100},
			"negative":      {Frequency: "weekly", Interval: -1},
			"unknown":       {Frequency: "hourly", Interval: 1},
			"monthly zero":  {Frequency: "monthly"},
			"monthly large": {Frequency: "monthly", Interval: 100},
		} {
			require.Empty(t, repeat(r, at("2031-01-15T12:00:00Z"), time.UTC), name)
		}
	})
	t.Run("January 31 2031 advances to February 28", func(t *testing.T) {
		due := at("2031-01-31T12:00:00Z")
		rule := repeat(recurrence{Frequency: "monthly", Interval: 1}, due, time.UTC)
		require.Equal(t, at("2031-02-28T12:00:00Z"), nextAfter(t, rule, due, time.UTC))
	})
	t.Run("January 31 2032 advances to February 29", func(t *testing.T) {
		due := at("2032-01-31T12:00:00Z")
		rule := repeat(recurrence{Frequency: "monthly", Interval: 1}, due, time.UTC)
		require.Equal(t, at("2032-02-29T12:00:00Z"), nextAfter(t, rule, due, time.UTC))
	})
	t.Run("owner zone decides the due day", func(t *testing.T) {
		// 2031-02-01T01:00Z is January 31 at 20:00 in New York.
		due := at("2031-02-01T01:00:00Z")
		rule := repeat(recurrence{Frequency: "monthly", Interval: 1}, due, ny)
		require.Equal(t, "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1", rule)
		next := nextAfter(t, rule, due, ny)
		require.Equal(t, 28, next.In(ny).Day())
		require.Equal(t, time.February, next.In(ny).Month())
		require.Equal(t, 20, next.In(ny).Hour())
		// The server-zone reading is the first of the month and does not clamp.
		require.Equal(t, "FREQ=MONTHLY;INTERVAL=1", repeat(recurrence{Frequency: "monthly", Interval: 1}, due, time.UTC))
	})
}

func TestKaneoConvertWithoutFinalColumn(t *testing.T) {
	ws := []workspace{{Projects: []project{{
		Name:    "Board",
		Columns: []column{{Slug: "a", Name: "A", Position: 1}, {Slug: "b", Name: "B", Position: 2}},
		Tasks:   []*task{{ID: "t1", Title: "Archived", Status: "archived"}},
	}}}}
	ps, err := convert(ws, nil, nil, unlimitedStorage, time.UTC)
	require.NoError(t, err)
	require.Equal(t, ps[1].Buckets[1].ID, ps[1].Tasks[0].BucketID)
}

// TestKaneoStartOnlyMonthly guards the wrong-result risk where a Kaneo monthly task with only a
// start date (Jan 31, no due date) imports with an unclamped rule and skips February on completion.
// It imports through Migrate, completes the task through the model, and reads the stored dates fresh.
func TestKaneoStartOnlyMonthly(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	upstream := fixtureServer(t)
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
			head, tail := text[:at], text[at:]
			tail = strings.Replace(tail, `"startDate": null`, `"startDate": "2031-01-31T12:00:00.000Z"`, 1)
			tail = strings.Replace(tail, `"dueDate": "2027-01-02T09:00:00.000Z"`, `"dueDate": null`, 1)
			text = head + tail
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(proxy.Close)
	require.NoError(t, (&Migrator{URL: proxy.URL, Token: "key"}).Migrate(&user.User{ID: 1}))

	s := db.NewSession()
	defer s.Close()
	imported := &models.Task{}
	found, err := s.Where("title = ?", "monthly 1").Get(imported)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEmpty(t, imported.Repeats)

	done := &models.Task{ID: imported.ID, Done: true}
	require.NoError(t, done.Update(s, &user.User{ID: 1}))
	require.NoError(t, s.Commit())

	fresh := db.NewSession()
	defer fresh.Close()
	after := &models.Task{}
	found, err = fresh.ID(imported.ID).Get(after)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "2031-02-28", after.StartDate.UTC().Format("2006-01-02"))
	require.True(t, after.DueDate.IsZero())
}

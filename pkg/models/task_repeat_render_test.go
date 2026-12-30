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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kentonium3/rrule-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertWireRule requires rendered to be a valid RFC 5545 RRULE value a strict client parser accepts.
func assertWireRule(t *testing.T, rendered string, due time.Time) *rrule.ROption {
	t.Helper()
	require.NotEmpty(t, rendered)
	assert.NotContains(t, rendered, "DTSTART")
	assert.NotContains(t, rendered, "\n")

	_, parts, err := ruleTextParts(rendered)
	require.NoError(t, err, rendered)
	require.NoError(t, checkRuleTextStructure(parts), rendered)
	if count, has := parts["COUNT"]; has {
		n, err := strconv.Atoi(count)
		require.NoError(t, err)
		assert.Positive(t, n, "COUNT must be positive")
		assert.NotContains(t, parts, "UNTIL", "COUNT and UNTIL are exclusive")
	}
	if until, has := parts["UNTIL"]; has {
		assert.Regexp(t, `^\d{8}T\d{6}Z$`, until, "UNTIL must be a UTC DATE-TIME")
	}
	if freq := parts["FREQ"]; freq != "MONTHLY" && freq != "YEARLY" {
		assert.NotRegexp(t, `BYDAY=[^;]*[+-]?\d[A-Z]{2}`, rendered, "no ordinal BYDAY under "+freq)
	}

	opt, err := rrule.StrToROption(rendered)
	require.NoError(t, err, rendered)
	opt.Dtstart = due
	_, err = rrule.NewRRule(*opt)
	require.NoError(t, err, rendered)
	return opt
}

// TestRenderStoredRRule_EquivalentToTheModel: for every stored shape, the rendered rule is a valid wire
// rule and, read by a strict client from DUE, gives the occurrences the model's own engine gives the
// stored task: the same first N, or the same list when the series ends.
func TestRenderStoredRRule_EquivalentToTheModel(t *testing.T) {
	longYearly := "FREQ=YEARLY;UNTIL=20300101;BYYEARDAY=1"
	for i := 2; len(longYearly)+len(","+strconv.Itoa(i)) <= 499; i++ {
		longYearly += "," + strconv.Itoa(i)
	}
	require.Greater(t, len(longYearly), 490)

	utc := time.UTC
	// A Monday: the due date is itself an instance of the weekly cases, as a saved series has it; the
	// model counts the current due date as one of COUNT.
	due := time.Date(2030, time.January, 7, 10, 0, 0, 0, utc)
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	type tcase struct {
		name   string
		stored string
		due    time.Time
		start  time.Time // the anchor when there is no due date
		zone   *time.Location
		// advances is false for a stored rule the model refuses to advance (sub-daily with a BY* part);
		// there is no occurrence list to compare, only a valid wire form.
		advances bool
		want     string // exact rendering when it is the point of the case
	}
	c := func(name, stored string, d time.Time, advances bool, want string) tcase {
		return tcase{name: name, stored: stored, due: d, zone: utc, advances: advances, want: want}
	}
	cases := []tcase{
		c("weekly BYDAY with COUNT", "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE,FR", due, true, "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE,FR"),
		c("hourly BYHOUR the policy rejects", "FREQ=HOURLY;INTERVAL=1;BYHOUR=9", due, false, "FREQ=HOURLY;INTERVAL=1;BYHOUR=9"),
		c("negative COUNT is unlimited", "FREQ=DAILY;COUNT=-5", due, true, "FREQ=DAILY"),
		c("zero COUNT is unlimited", "FREQ=DAILY;COUNT=0", due, true, "FREQ=DAILY"),
		c("ordinal BYDAY under WEEKLY", "FREQ=WEEKLY;BYDAY=2MO", due, true, "FREQ=WEEKLY;BYDAY=MO"),
		c("negative ordinal BYDAY under DAILY", "FREQ=DAILY;BYDAY=-1FR,MO", due, true, ""),
		c("ordinal BYDAY under MONTHLY is kept", "FREQ=MONTHLY;BYDAY=2MO", due, true, "FREQ=MONTHLY;BYDAY=+2MO"),
		c("inline DTSTART", "FREQ=DAILY;DTSTART=20260101T090000Z", due, true, "FREQ=DAILY"),
		c("two-line DTSTART", "DTSTART:20260101T090000Z\nRRULE:FREQ=DAILY", due, true, "FREQ=DAILY"),
		c("two-line TZID DTSTART", "DTSTART;TZID=America/New_York:20260101T090000\nRRULE:FREQ=DAILY;COUNT=5", due, true, ""),
		c("DATE UNTIL", "FREQ=DAILY;UNTIL=20300120", due, true, "FREQ=DAILY;UNTIL=20300120T000000Z"),
		c("floating UNTIL", "FREQ=DAILY;UNTIL=20300120T120000", due, true, "FREQ=DAILY;UNTIL=20300120T120000Z"),
		c("UTC UNTIL", "FREQ=DAILY;UNTIL=20300120T120000Z", due, true, "FREQ=DAILY;UNTIL=20300120T120000Z"),
		c("COUNT and UNTIL, UNTIL binds", "FREQ=DAILY;COUNT=20;UNTIL=20300110T000000Z", due, true, "FREQ=DAILY;COUNT=3"),
		c("COUNT and UNTIL, COUNT binds", "FREQ=DAILY;COUNT=3;UNTIL=20301231T000000Z", due, true, "FREQ=DAILY;COUNT=3"),
		c("duplicate BY values", "FREQ=WEEKLY;BYDAY=MO,MO,WE;BYHOUR=9,9", due, true, ""),
		c("month-end clamp rule", "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1", time.Date(2030, time.January, 31, 10, 0, 0, 0, utc), true, ""),
		c("legacy rule longer than the column once serialised", longYearly, time.Date(2029, time.January, 5, 10, 0, 0, 0, utc), true, ""),
		// The task's zone decides which bound ends the series: New York daily at 09:00, due Nov 2 2030.
		// DST ends on Nov 3, so the next local 09:00 is 14:00Z, past UNTIL 13:30Z. The series is the due
		// date alone, and a UTC comparison (13:00Z) would have kept COUNT=2.
		{name: "New York zone: UNTIL cuts the series a day early", stored: "FREQ=DAILY;COUNT=2;UNTIL=20301103T133000Z",
			due: time.Date(2030, time.November, 2, 13, 0, 0, 0, utc), zone: ny, advances: true, want: "FREQ=DAILY;COUNT=1"},
		// A long series: UNTIL ends it after 2001 steps, well before COUNT=3000. The render must not
		// advertise more occurrences than the model gives.
		c("COUNT beyond a long series, UNTIL binds after 2000 steps", "FREQ=DAILY;COUNT=3000;UNTIL=20350624T000000Z", time.Date(2030, time.January, 1, 0, 0, 0, 0, utc), true, ""),
		// No due date: the model steps from the stored start and honours the cutoff.
		{name: "UTC, DTSTART only, COUNT beyond UNTIL", stored: "FREQ=DAILY;COUNT=10;UNTIL=20300108T000000Z",
			start: time.Date(2030, time.January, 7, 10, 0, 0, 0, utc), zone: utc, advances: true, want: "FREQ=DAILY;COUNT=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &Task{Repeats: tc.stored, DueDate: tc.due, StartDate: tc.start}
			rendered, ok := RenderStoredRRule(task, func() *time.Location { return tc.zone })
			require.True(t, ok, "a parseable stored rule always renders")
			if tc.want != "" {
				assert.Equal(t, tc.want, rendered)
			}
			anchor := tc.due
			if anchor.IsZero() {
				anchor = tc.start
			}
			opt := assertWireRule(t, rendered, anchor)

			// The model's own series, in the task's zone: the moved anchor date after each completion.
			var model []time.Time
			reason := noNextReason("")
			in := completionInput(task, nil, anchor, tc.zone)
			for len(model) < 12 {
				res := nextOccurrence(in)
				if res.Reason != "" {
					reason = res.Reason
					break
				}
				in = nextOccurrenceStep(in, res)
				if !tc.due.IsZero() {
					model = append(model, in.Due.At)
				} else {
					model = append(model, in.Start.At)
				}
			}
			if !tc.advances {
				assert.Empty(t, model)
				assert.Equal(t, reasonPolicyRejected, reason)
				return
			}
			if reason == "" {
				require.Len(t, model, 12)
			} else {
				require.Contains(t, []noNextReason{reasonCountExhausted, reasonUntilPassed, reasonNoOccurrence}, reason, "the series ended")
			}

			// With both bounds stored the rendered COUNT is the model's whole series, anchor included.
			if strings.Contains(tc.stored, "COUNT=") && strings.Contains(tc.stored, "UNTIL=") {
				whole := 0
				full := completionInput(task, nil, anchor, tc.zone)
				for whole < 20000 {
					res := nextOccurrence(full)
					if res.Reason != "" {
						break
					}
					full = nextOccurrenceStep(full, res)
					whole++
				}
				assert.Equal(t, "COUNT="+strconv.Itoa(whole+1), partOf(rendered, "COUNT"), "the whole series, never more than the model gives")
			}

			// A strict client reads the wire rule from DUE (DTSTART) as an instant.
			rule, err := rrule.NewRRule(*opt)
			require.NoError(t, err)
			client := rule.Between(anchor, anchor.AddDate(60, 0, 0), false)
			if len(client) > len(model) && reason == "" {
				client = client[:len(model)]
			}
			require.Len(t, client, len(model), "model reason %q", reason)
			for i := range client {
				assert.True(t, client[i].Equal(model[i]), "occurrence %d: client %s, model %s", i, client[i], model[i])
			}
		})
	}
}

// partOf is the KEY=value part of a rendered rule, "" when absent.
func partOf(rule, key string) string {
	for _, p := range strings.Split(rule, ";") {
		if strings.HasPrefix(p, key+"=") {
			return p
		}
	}
	return ""
}

// TestRenderStoredRRule_UnparseableIsOmitted: text that does not parse has no wire form, and the model
// does not advance such a task either.
func TestRenderStoredRRule_UnparseableIsOmitted(t *testing.T) {
	for _, raw := range []string{"", "   ", "FREQ=SOMETIMES", "not a rule"} {
		_, ok := RenderStoredRRule(&Task{Repeats: raw}, nil)
		assert.False(t, ok, raw)
	}
}

// A stored COUNT+UNTIL rule must not make a render simulate thousands of dense occurrences, and no
// new write stores the combination.
func TestRenderStoredRRule_CountAndUntilIsCheap(t *testing.T) {
	list := func(n int) string {
		values := make([]string, n)
		for i := range values {
			values[i] = strconv.Itoa(i)
		}
		return strings.Join(values, ",")
	}
	due := time.Date(2030, time.January, 7, 10, 0, 0, 0, time.UTC)
	rule := "FREQ=DAILY;COUNT=10000;UNTIL=99991231T000000Z;BYHOUR=" + list(24) + ";BYMINUTE=" + list(60) + ";BYSECOND=" + list(6)

	start := time.Now()
	rendered, ok := RenderStoredRRule(&Task{Repeats: rule, DueDate: due}, nil)
	elapsed := time.Since(start)

	require.True(t, ok)
	assertWireRule(t, rendered, due)
	assert.Less(t, elapsed, raceSlowdown*500*time.Millisecond)

	const both = "FREQ=DAILY;COUNT=3;UNTIL=20301231T000000Z"
	require.Error(t, validateRRule(both))
	_, ok = NormalizeRRule(both)
	assert.False(t, ok)
}

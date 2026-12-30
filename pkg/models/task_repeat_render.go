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
	"regexp"
	"strings"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"

	"github.com/kentonium3/rrule-go"
)

var untilPart = regexp.MustCompile(`UNTIL=[^;]*`)

// RenderStoredRRule is a stored rule as a CalDAV client should read it: the rule the model executes,
// written as a valid RFC 5545 RRULE. It is for reading only; it never applies the creation policy or
// the storage length, because a stored rule the model keeps, advances and duplicates must still render.
//
// The model's interpretation is reused, not re-implemented: the rule is parsed with parseRuleText and
// reduced to the options the engine evaluates (boundedForEvaluation: duplicate values dropped), then
// only what the model itself ignores or reads differently from the wire grammar is normalised:
//
//   - DTSTART in the stored text is dropped. The model never anchors on it, the task's due date is the
//     anchor, so DUE plus this RRULE reproduces the model's occurrences.
//   - COUNT <= 0 is no limit (rrule-go and the model read a negative COUNT as none): no COUNT part.
//   - An ordinal BYDAY (2MO) under any frequency finer than MONTHLY is every such weekday for rrule-go
//     and the model: the ordinal is dropped.
//   - UNTIL is always a UTC DATE-TIME, at the instant the model uses for its cutoff (a DATE or floating
//     UNTIL is read in UTC).
//   - COUNT and UNTIL are never both written. The model stops at whichever comes first, so the series is
//     run through the model's own occurrence computation (nextOccurrence and nextOccurrenceStep, the
//     engine completion uses) from the task's effective anchor (its due date, else start, else end)
//     in the task's zone, and COUNT is written as the length that run gives, the anchor included.
//     That is exact in the zone, whichever bound ended the series.
//
// t supplies the rule (Repeats), the anchor dates and RepeatsFromCurrentDate; zoneOf resolves the
// task's zone and is called only when COUNT and UNTIL are both stored (nil or a nil result is UTC).
//
// ok is false only for text that does not parse (the model does not advance such a task either).
func RenderStoredRRule(t *Task, zoneOf func() *time.Location) (rendered string, ok bool) {
	raw := strings.TrimSpace(t.Repeats)
	if raw == "" {
		return "", false
	}
	opt, err := parseRuleText(raw)
	if err != nil {
		return "", false
	}
	r := *opt
	if bounded, err := boundedForEvaluation(opt); err == nil {
		r = bounded
	}
	r.Dtstart = time.Time{}
	if r.Count < 0 {
		r.Count = 0
	}
	if r.Freq > rrule.MONTHLY && len(r.Byweekday) > 0 {
		days := []rrule.Weekday{rrule.MO, rrule.TU, rrule.WE, rrule.TH, rrule.FR, rrule.SA, rrule.SU}
		plain := make([]rrule.Weekday, 0, len(r.Byweekday))
		seen := map[int]bool{}
		for _, wd := range r.Byweekday {
			if d := wd.Day(); !seen[d] {
				seen[d] = true
				plain = append(plain, days[d])
			}
		}
		r.Byweekday = plain
	}

	keepUntil := !r.Until.IsZero()
	if r.Count > 0 && keepUntil {
		if n, determined := boundedSeriesLength(t, raw, zoneOf, r.Count); determined {
			r.Count = n
			keepUntil = false
			log.Debugf("[CalDAV] Stored rule %q has both COUNT and UNTIL; rendering COUNT=%d, the model's series length", raw, n)
		} else {
			// Undetermined: write the bound that cannot advertise more than the model's series.
			r.Count = 0
			log.Debugf("[CalDAV] Stored rule %q has both COUNT and UNTIL and the model's series length is undetermined; rendering UNTIL only", raw)
		}
	}

	rendered = r.RRuleString()
	if keepUntil {
		utc := r.Until.UTC().Format("20060102T150405Z")
		rendered = untilPart.ReplaceAllString(rendered, "UNTIL="+utc)
	} else {
		rendered = untilPart.ReplaceAllString(rendered, "")
		rendered = strings.ReplaceAll(rendered, ";;", ";")
		rendered = strings.TrimSuffix(rendered, ";")
	}
	return rendered, true
}

// The budget of boundedSeriesLength, spent on every render: at most maxRenderSteps steps, and at
// most maxRenderWork occurrences over all of them (a step materialises about one period).
const (
	maxRenderSteps = 2_500
	maxRenderWork  = 100_000
)

// renderSteps is how many steps the budget allows for a rule.
func renderSteps(raw string) int {
	opt, err := parseRuleText(raw)
	if err != nil {
		return 0
	}
	bounded, err := boundedForEvaluation(opt)
	if err != nil {
		return 0
	}
	perPeriod := periodDays[bounded.Freq]
	for _, times := range [][]int{bounded.Byhour, bounded.Byminute, bounded.Bysecond} {
		perPeriod *= max(1, len(times))
	}
	return min(maxRenderSteps, maxRenderWork/max(1, perPeriod))
}

// boundedSeriesLength is how many occurrences the model gives the task's series, anchor included, when
// COUNT and UNTIL are both stored: the model's engine is stepped from the anchor in the task's zone
// until it stops. COUNT bounds the walk, capped by the render budget (renderSteps). determined is
// false when the walk cannot answer: no anchor, a refusal that is not the series ending, or a series
// still running at the cap. The caller then renders UNTIL alone, which is valid but, for a COUNT
// beyond the budget, can advertise more than the series.
func boundedSeriesLength(t *Task, raw string, zoneOf func() *time.Location, stored int) (length int, determined bool) {
	anchor := t.DueDate
	if anchor.IsZero() {
		anchor = t.StartDate
	}
	if anchor.IsZero() {
		anchor = t.EndDate
	}
	if anchor.IsZero() {
		return 0, false
	}
	zone := time.UTC
	if zoneOf != nil {
		if z := zoneOf(); z != nil {
			zone = z
		}
	}
	in := completionInput(&Task{
		Repeats: raw, RepeatsFromCurrentDate: t.RepeatsFromCurrentDate,
		DueDate: t.DueDate, StartDate: t.StartDate, EndDate: t.EndDate,
	}, nil, anchor, zone)
	for steps := 0; steps < min(stored, renderSteps(raw)); steps++ {
		res := nextOccurrence(in)
		if res.Reason == "" {
			in = nextOccurrenceStep(in, res)
			continue
		}
		if res.Reason == reasonCountExhausted || res.Reason == reasonUntilPassed || res.Reason == reasonNoOccurrence {
			return steps + 1, true
		}
		return 0, false
	}
	return 0, false
}

// RenderZoneOf is the zone resolver RenderStoredRRule takes for a stored task: the zone of the
// project's owner, else the server's. The reading user's own zone is not known where a calendar is
// rendered, so it is not used; completion prefers it.
func RenderZoneOf(t *Task) func() *time.Location {
	return func() *time.Location {
		s := db.NewReadSession()
		defer s.Close()
		if loc, ok := projectOwnerZone(s, t.ProjectID); ok {
			return loc
		}
		return config.GetTimeZone()
	}
}

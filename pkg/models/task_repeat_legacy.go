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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/web"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kentonium3/rrule-go"
	"xorm.io/xorm"
)

// repeat_after and repeat_mode are the recurrence fields of the pre-RRULE API, which the official
// apps still read and write. They are never stored: reads derive them from the stored rule.

// LegacyRepeatValue is repeat_after or repeat_mode. It marshals as a number.
type LegacyRepeatValue struct {
	Value int64
	Sent  bool // a decoded request or file carried the field
}

// MarshalJSON implements json.Marshaler.
func (v LegacyRepeatValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.Value)
}

// UnmarshalJSON implements json.Unmarshaler. null is the same as absent.
func (v *LegacyRepeatValue) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	v.Sent = true
	return json.Unmarshal(data, &v.Value)
}

// Schema implements huma.SchemaProvider.
func (LegacyRepeatValue) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeInteger, Format: "int64"}
}

const (
	legacyRepeatModeDefault         = 0
	legacyRepeatModeMonth           = 1
	legacyRepeatModeFromCurrentDate = 2

	// maxLegacyRepeatAfter is upstream's cap on repeat_after: ten years.
	maxLegacyRepeatAfter = 10 * 365 * 24 * 3600
)

var legacySecondsPerFreq = map[rrule.Frequency]int64{
	rrule.WEEKLY:   7 * 24 * 3600,
	rrule.DAILY:    24 * 3600,
	rrule.HOURLY:   3600,
	rrule.MINUTELY: 60,
	rrule.SECONDLY: 1,
}

// legacyRepeatOf returns the repeat_after/repeat_mode pair which means the same as rule, or 0, 0
// when there is none. It must only depend on its arguments: a write compares against it.
func legacyRepeatOf(rule string, fromCurrentDate bool, due time.Time) (after, mode int64) {
	if rule == "" {
		return 0, legacyRepeatModeDefault
	}
	opt, err := parseRuleText(rule)
	if err != nil || opt.Count != 0 || !opt.Until.IsZero() || !opt.Dtstart.IsZero() ||
		len(opt.Bymonth)+len(opt.Byyearday)+len(opt.Byweekno)+len(opt.Byhour)+
			len(opt.Byminute)+len(opt.Bysecond)+len(opt.Byeaster) != 0 {
		return 0, legacyRepeatModeDefault
	}
	interval := int64(max(opt.Interval, 1))

	if opt.Freq == rrule.MONTHLY {
		plain := len(opt.Byweekday)+len(opt.Bymonthday)+len(opt.Bysetpos) == 0
		if interval == 1 && !fromCurrentDate && (plain || isLegacyMonthEnd(opt)) {
			return 0, legacyRepeatModeMonth
		}
		return 0, legacyRepeatModeDefault
	}

	unit, ok := legacySecondsPerFreq[opt.Freq]
	if !ok || len(opt.Bymonthday)+len(opt.Bysetpos) != 0 || interval > maxIntervalByHorizon[opt.Freq] {
		return 0, legacyRepeatModeDefault
	}
	if len(opt.Byweekday) != 0 {
		// Weekly on the due date's own weekday is a plain interval.
		if opt.Freq != rrule.WEEKLY || len(opt.Byweekday) != 1 || opt.Byweekday[0].N() != 0 || due.IsZero() ||
			(int(due.In(config.GetTimeZone()).Weekday())+6)%7 != opt.Byweekday[0].Day() {
			return 0, legacyRepeatModeDefault
		}
	}
	if fromCurrentDate {
		return interval * unit, legacyRepeatModeFromCurrentDate
	}
	return interval * unit, legacyRepeatModeDefault
}

// isLegacyMonthEnd reports the monthly rule the legacy conversion writes for a due day of 29 to 31.
func isLegacyMonthEnd(opt *rrule.ROption) bool {
	days := sortedInts(opt.Bymonthday)
	return len(opt.Byweekday) == 0 && slices.Equal(opt.Bysetpos, []int{-1}) && len(days) >= 2 && len(days) <= 4 &&
		slices.Equal(days, []int{28, 29, 30, 31}[:len(days)])
}

// populateRepeat fills the recurrence fields of a response from the stored rule.
func (t *Task) populateRepeat() {
	t.Repeat = taskRepeatFromRRule(t.Repeats)
	t.setLegacyRepeat()
}

func (t *Task) setLegacyRepeat() {
	after, mode := legacyRepeatOf(t.Repeats, t.RepeatsFromCurrentDate, t.DueDate)
	t.RepeatAfter = LegacyRepeatValue{Value: after}
	t.RepeatMode = LegacyRepeatValue{Value: mode}
}

// AfterLoad derives the legacy fields of every task read from the database. Values a request
// carried are left alone.
func (t *Task) AfterLoad() {
	if !t.RepeatAfter.Sent && !t.RepeatMode.Sent {
		t.setLegacyRepeat()
	}
}

// v1Keys records which recurrence keys a v1 task body carried.
type v1Keys struct{ body, repeat, fromCurrentDate bool }

// NoteV1Body records that the task was decoded from the v1 JSON body raw. The v1 update replaces
// the whole task, but clients of the pre-RRULE API do not know repeat: only a body which has the
// key can change or remove the rule through it.
func (t *Task) NoteV1Body(raw []byte) {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return
	}
	t.v1 = v1Keys{body: true}
	for k := range keys {
		t.v1.repeat = t.v1.repeat || strings.EqualFold(k, "repeat")
		t.v1.fromCurrentDate = t.v1.fromCurrentDate || strings.EqualFold(k, "repeats_from_current_date")
	}
}

// applyLegacyRepeat maps a write by a client of the pre-RRULE API onto the write path, before
// resolveCreateRepeat or resolveUpdateRepeat. stored is the task before the write, empty on create.
//
//  1. A repeat or repeats_rrule which differs from the stored rule wins.
//  2. Else a repeat_after/repeat_mode pair which differs from the one derived from the stored rule
//     replaces the rule; 0, 0 removes it. An echoed pair says nothing, whatever the rule is.
//  3. Else the stored rule is kept, unless the write removes it explicitly.
func applyLegacyRepeat(s *xorm.Session, a web.Auth, t, stored *Task, projectID int64) error {
	// Duplication, completion restore and CalDAV bring their own rule.
	if t.copiesStoredRule || (t.op != nil && (t.op.restore != nil || t.op.caldav)) {
		return nil
	}
	if t.Repeats != "" && t.Repeats != stored.Repeats {
		return nil
	}
	sent := t.RepeatAfter.Sent || t.RepeatMode.Sent
	if (!sent && !t.v1.body) || changesRepeat(stored.Repeats, t) {
		return nil
	}

	if sent {
		changed, err := t.applyLegacyPair(s, a, stored, projectID)
		if changed || err != nil {
			return err
		}
	}

	// A v1 body may lack the flag, and a v2 body with only the legacy pair is from an old client.
	keepFlag := (t.v1.body && !t.v1.fromCurrentDate) || (!t.v1.body && t.Repeat == nil && t.RepeatsText == nil)
	if t.Repeat == nil {
		// A v1 repeat: null, or the v2 clear which echoes repeats_rrule.
		if t.v1.repeat || t.RepeatsText != nil {
			return nil
		}
		t.Repeats = stored.Repeats
	}
	if keepFlag {
		t.RepeatsFromCurrentDate = stored.RepeatsFromCurrentDate
	}
	return nil
}

// changesRepeat reports whether repeat or repeats_rrule ask for another rule than the stored one.
func changesRepeat(stored string, t *Task) bool {
	if t.Repeat != nil {
		projection := taskRepeatFromRRule(stored)
		if projection == nil || (!repeatsEqual(t.Repeat, projection) && !isStaleCount(t.Repeat, projection)) {
			return true
		}
	}
	if t.RepeatsText == nil {
		return false
	}
	text := stripRulePrefix(*t.RepeatsText)
	if text == stored {
		return false
	}
	canon, err := ValidateRuleText(text)
	return err != nil || !isValidatedRuleEcho(stored, canon)
}

// applyLegacyPair replaces the rule of t when its repeat_after/repeat_mode differ from stored.
func (t *Task) applyLegacyPair(s *xorm.Session, a web.Auth, stored *Task, projectID int64) (changed bool, err error) {
	derivedAfter, derivedMode := legacyRepeatOf(stored.Repeats, stored.RepeatsFromCurrentDate, stored.DueDate)

	// A field which was not sent is unchanged. Monthly ignores repeat_after, so a client which
	// only sends a new interval leaves it.
	after, mode := derivedAfter, derivedMode
	if t.RepeatAfter.Sent {
		after = t.RepeatAfter.Value
	}
	switch {
	case t.RepeatMode.Sent:
		mode = t.RepeatMode.Value
	case mode == legacyRepeatModeMonth && after != derivedAfter:
		mode = legacyRepeatModeDefault
	}
	if after == derivedAfter && mode == derivedMode {
		return false, nil
	}

	if after < 0 || after > maxLegacyRepeatAfter {
		return false, ErrInvalidData{Message: fmt.Sprintf("repeat_after must be between 0 and %d seconds.", maxLegacyRepeatAfter)}
	}
	if mode < legacyRepeatModeDefault || mode > legacyRepeatModeFromCurrentDate {
		return false, ErrInvalidData{Message: "repeat_mode must be 0, 1 or 2."}
	}

	loc := config.GetTimeZone()
	if mode == legacyRepeatModeMonth && !t.DueDate.IsZero() {
		loc = resolveTaskZone(s, a, projectID)
	}
	t.Repeats, t.RepeatsFromCurrentDate = legacyRule(after, mode, t.DueDate, loc)
	t.Repeat, t.RepeatsText = nil, nil
	return true, nil
}

// legacyRule converts a repeat_after/repeat_mode pair to a rule, as migration 20261022220000 does.
func legacyRule(after, mode int64, due time.Time, loc *time.Location) (rule string, fromCurrentDate bool) {
	if mode == legacyRepeatModeMonth {
		if !due.IsZero() {
			if day := due.In(loc).Day(); day >= 29 {
				days := []string{"28", "29", "30", "31"}[:day-27]
				return "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=" + strings.Join(days, ",") + ";BYSETPOS=-1", false
			}
		}
		return "FREQ=MONTHLY;INTERVAL=1", false
	}
	if after <= 0 {
		return "", false
	}
	// The largest unit which divides the interval evenly.
	for _, u := range []struct {
		freq    string
		seconds int64
	}{{"WEEKLY", 7 * 24 * 3600}, {"DAILY", 24 * 3600}, {"HOURLY", 3600}, {"MINUTELY", 60}, {"SECONDLY", 1}} {
		if after%u.seconds == 0 {
			rule = fmt.Sprintf("FREQ=%s;INTERVAL=%d", u.freq, after/u.seconds)
			break
		}
	}
	return rule, mode == legacyRepeatModeFromCurrentDate
}

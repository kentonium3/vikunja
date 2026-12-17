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
	"time"

	"github.com/kentonium3/rrule-go"
)

// MarkV2Rule marks a task written through the v2 API, so a new or changed recurrence rule
// must conform to RFC 5545 section 3.3.10 (checkStrictRule). Every v2 handler that writes
// tasks must call it on each task it hands to the model; unmarked writes (v1, CalDAV, import,
// duplication, completion restore) keep accepting what they accept today.
func (t *Task) MarkV2Rule() { t.strictRule = true }

// checkStrictRule refuses a rule that RFC 5545 section 3.3.10 forbids, or that carries the
// BYEASTER extension. It runs only on a v2 write whose rule is new or changed: an unchanged
// stored rule, however it was stored, is never re-checked. Its input is always canonical
// (RRuleString or toRRule output), so it may call rrule-go directly instead of parseRuleText.
func checkStrictRule(rule string) error {
	opt, err := rrule.Parser{}.ROption(stripRulePrefix(rule), time.UTC)
	if err != nil {
		return ErrInvalidData{Message: "Invalid RRULE: " + err.Error()}
	}
	if len(opt.Byeaster) > 0 {
		return ErrInvalidData{Message: "Invalid RRULE: BYEASTER is not part of RFC 5545; remove it"}
	}
	return nil
}

// strictDecision applies checkStrictRule to a v2 write's decision when it sets a new rule.
func strictDecision(t *Task, decision repeatDecision, err error) (repeatDecision, error) {
	if err != nil || !t.strictRule || decision.Keep || decision.Repeats == "" {
		return decision, err
	}
	if err := checkStrictRule(decision.Repeats); err != nil {
		return repeatDecision{}, err
	}
	return decision, nil
}

// ValidateNewV2Rule validates a rule exactly as a v2 write validates a new rule: the structured
// repeat (ValidateRepeat) or the rule text (ValidateRuleText), then checkStrictRule. The
// occurrence preview uses it, so it refuses what saving the rule as a new rule would refuse.
func ValidateNewV2Rule(repeat *TaskRepeat, text *string) (string, error) {
	var rule string
	var err error
	if repeat != nil {
		rule, err = ValidateRepeat(repeat)
	} else if text != nil {
		rule, err = ValidateRuleText(*text)
	}
	if err != nil || rule == "" {
		return rule, err
	}
	if err := checkStrictRule(rule); err != nil {
		return "", err
	}
	return rule, nil
}

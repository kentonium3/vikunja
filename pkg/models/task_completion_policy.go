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
	"slices"
	"time"

	"xorm.io/xorm"

	"code.vikunja.io/api/pkg/config"
)

// CalDAVRuleKind is how a CalDAV PUT carried the task's RRULE.
type CalDAVRuleKind int

const (
	// CalDAVRuleOmitted: the VTODO has no RRULE property. The rule is removed, as for an explicit clear,
	// except on a not-done-to-done completion, which keeps the stored rule and advances it.
	CalDAVRuleOmitted CalDAVRuleKind = iota
	// CalDAVRuleValid: a readable, accepted rule (CalDAVRuleIntent.Rule, canonical).
	CalDAVRuleValid
	// CalDAVRuleClear: an RRULE property with an empty value. The rule is removed, and the
	// update does not advance the task.
	CalDAVRuleClear
	// CalDAVRuleUnreadable: a nonempty value that is not an acceptable rule. The stored rule is kept.
	CalDAVRuleUnreadable
)

// CalDAVRuleIntent is the four-state decision about a CalDAV PUT's RRULE. Which stored rule it
// applies to is decided under the task's write lock (see Task.SetCalDAVRuleIntent).
type CalDAVRuleIntent struct {
	Kind CalDAVRuleKind
	// Rule is the canonical rule for CalDAVRuleValid, else empty.
	Rule string
}

// ClassifyCalDAVRRule classifies an incoming RRULE property: present is whether the property
// exists at all (names are case-insensitive, the caller's concern), value its text. An empty
// value, with or without the RRULE: prefix, is an explicit clear. Otherwise the text goes
// through ruleTextParts, which upper-cases keys and values and refuses a repeated part, then
// every COUNT is checked to be a positive integer before normalisation can erase it (COUNT=0
// would otherwise read as an unlimited rule), then NormalizeRRule decides acceptance.
func ClassifyCalDAVRRule(present bool, value string) CalDAVRuleIntent {
	if !present {
		return CalDAVRuleIntent{}
	}
	if value == "" {
		return CalDAVRuleIntent{Kind: CalDAVRuleClear}
	}
	text := stripRulePrefix(value)
	if text == "" {
		// Whitespace only, or RRULE: left over from RRULE:RRULE:: not an empty property.
		return CalDAVRuleIntent{Kind: CalDAVRuleUnreadable}
	}
	order, parts, err := ruleTextParts(text)
	if err != nil {
		return CalDAVRuleIntent{Kind: CalDAVRuleUnreadable}
	}
	if count, ok := parts["COUNT"]; ok && !positiveCount(count) {
		return CalDAVRuleIntent{Kind: CalDAVRuleUnreadable}
	}
	normalized, ok := NormalizeRRule(joinRuleTextParts(order, parts))
	if !ok {
		return CalDAVRuleIntent{Kind: CalDAVRuleUnreadable}
	}
	return CalDAVRuleIntent{Kind: CalDAVRuleValid, Rule: normalized}
}

func positiveCount(value string) bool {
	if !positiveInteger.MatchString(value) {
		return false
	}
	for _, c := range value {
		if c != '0' {
			return true
		}
	}
	return false
}

// taskOperation is the private, per-operation state a write carries beside the task. Nothing in it
// is serialised, stored or copied by cloning, and the write resets it on every exit (the
// completion record it produced excepted, which is the response's).
type taskOperation struct {
	caldav  bool
	rule    CalDAVRuleIntent
	locked  Task                        // the write-locked row, for judging a CalDAV echo
	zone    func() *time.Location       // the task's zone, for rendering the locked rule
	v2      bool                        // a v2 single-task write: resolved policy, Undo capture
	reason  noNextReason                // the engine's outcome for this write's completion
	restore *TaskCompletionRestoreState // set only by a matched completion restore
	undo    *TaskCompletionRecord
}

func (t *Task) operation() *taskOperation {
	if t.op == nil {
		t.op = &taskOperation{}
	}
	return t.op
}

// SetCalDAVRuleIntent records how this CalDAV PUT carried the RRULE. The update then selects the
// rule under the write lock: unreadable keeps the stored rule; a valid rule that is the locked
// occurrence's own rendering (including one with a higher COUNT, a stale client's) keeps the exact
// stored text; any other valid rule replaces it before the completion advances; an explicit clear
// removes it and the completion does not advance; an omitted rule removes it too, except on a
// not-done-to-done completion, where it keeps the stored rule and the completion advances (a client
// that completes with a short body must not end the series).
func (t *Task) SetCalDAVRuleIntent(intent CalDAVRuleIntent) {
	op := t.operation()
	op.caldav, op.rule = true, intent
}

// MarkV2Write marks this task as the body of a v2 single-task write: a completion then steps from
// the policy the write resolved, and returns a CompletionUndo record.
func (t *Task) MarkV2Write() { t.operation().v2 = true }

// CompletionUndo is the record of the recurring completion this write performed, or nil.
func (t *Task) CompletionUndo() *TaskCompletionRecord {
	if t.op == nil {
		return nil
	}
	return t.op.undo
}

func (t *Task) resetOperation() {
	if t.op != nil {
		t.op = &taskOperation{undo: t.op.undo}
	}
}

// beginOperation runs under the task's write lock, before the update changes anything. It keeps
// the locked row for CalDAV echo checks and, for a v2 write that completes a recurring task, the
// completion's pre-state (deep-copied: completion mutates the reminders in place).
func (t *Task) beginOperation(s *xorm.Session, locked *Task) *completionPre {
	op := t.op
	if op == nil {
		return nil
	}
	if op.caldav {
		op.locked = *locked
		// The zone GET and REPORT render in (owner, then server), in this transaction.
		op.zone = func() *time.Location {
			if loc, ok := projectOwnerZone(s, locked.ProjectID); ok {
				return loc
			}
			return config.GetTimeZone()
		}
	}
	if op.v2 && !locked.Done && t.Done && locked.isRepeating() {
		return &completionPre{state: completionStateOf(locked), op: op}
	}
	return nil
}

// completesFromOpen reports a CalDAV write that moves the write-locked task from not done to done.
func (t *Task) completesFromOpen() bool {
	return t.op != nil && t.op.caldav && !t.op.locked.Done && t.Done
}

// clearsWithoutAdvance is an explicit CalDAV clear that completes a previously recurring open
// task: the one case where the early done-bucket routing would step the stored rule.
func (t *Task) clearsWithoutAdvance() bool {
	return t.completesFromOpen() && t.op.rule.Kind == CalDAVRuleClear && t.op.locked.isRepeating()
}

// shapeCompletion adjusts the task a completion steps from: an explicit CalDAV clear steps
// nothing, and a v2 write steps with the policy it resolved (v1 keeps the stored one unless the
// rule is replaced too).
func (t *Task) shapeCompletion(completedFrom *Task, replacesRule bool) {
	if t.clearsWithoutAdvance() {
		completedFrom.Repeats = ""
	}
	if t.op != nil && t.op.v2 && !replacesRule {
		completedFrom.RepeatsFromCurrentDate = t.RepeatsFromCurrentDate
	}
}

// restoreDoneAt installs a matched restore's prior done_at after the merge and makes sure the
// column is written: done_at is otherwise system-controlled.
func (t *Task) restoreDoneAt(stored *Task, cols []string) []string {
	if t.op == nil || t.op.restore == nil {
		return cols
	}
	stored.DoneAt = t.op.restore.DoneAt
	if !slices.Contains(cols, "done_at") {
		cols = append(cols, "done_at")
	}
	return cols
}

// noteCompletionOutcome keeps the engine's reason for this completion (empty: it advanced).
func (t *Task) noteCompletionOutcome(reason noNextReason) {
	if t.op != nil {
		t.op.reason = reason
	}
}

// resolveIntentRepeat decides the stored rule when a private intent drives the write; handled is
// false for an ordinary write. It runs under the write lock, so stored is the locked rule.
func (t *Task) resolveIntentRepeat(stored string) (decision repeatDecision, handled bool, err error) {
	op := t.op
	switch {
	case op == nil:
		return repeatDecision{}, false, nil
	case op.restore != nil:
		// The record's own rule, exactly: syntax and bounds only, DTSTART accepted.
		decision, err = resolveCopiedRepeat(t.Repeats)
		return decision, true, err
	case !op.caldav:
		return repeatDecision{}, false, nil
	}
	// The hydrated projection of the pre-lock read must not disagree with the selected text.
	t.Repeat, t.RepeatsText = nil, nil
	if op.rule.Kind == CalDAVRuleClear || (op.rule.Kind == CalDAVRuleOmitted && !t.completesFromOpen()) {
		return repeatDecision{}, true, nil
	}
	if op.rule.Kind == CalDAVRuleValid && !t.isCalDAVEcho(stored, op.rule.Rule) {
		decision, err = resolveIncomingRepeat(stored, nil, op.rule.Rule)
		return decision, true, err
	}
	// Unreadable and echoed rules, and an omitted rule on a completion, keep the locked text
	// byte-identical.
	return repeatDecision{Repeats: stored, Keep: true}, true, nil
}

// isCalDAVEcho reports whether incoming is what the locked occurrence renders as for a CalDAV
// client, or that rendering with a higher COUNT (a client that read it before a completion
// lowered COUNT). Such a PUT changes nothing about the rule, even though the rendering drops
// the stored DTSTART and collapses COUNT with UNTIL; a genuine replacement differs in
// some other part, or lowers COUNT.
func (t *Task) isCalDAVEcho(stored, incoming string) bool {
	locked := t.op.locked
	locked.Repeats = stored
	rendered, ok := RenderStoredRRule(&locked, t.op.zone)
	if !ok {
		return false
	}
	renderedOpt, err := parseRuleText(rendered)
	if err != nil {
		return false
	}
	incomingOpt, err := parseRuleText(incoming)
	if err != nil {
		return false
	}
	if renderedOpt.Count > 0 && incomingOpt.Count > renderedOpt.Count {
		incomingOpt.Count = renderedOpt.Count
	}
	return normaliseROption(incomingOpt) == normaliseROption(renderedOpt)
}

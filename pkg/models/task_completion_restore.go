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

	"code.vikunja.io/api/pkg/web"
)

// TaskCompletionReminder is a reminder's public value, without its storage id.
type TaskCompletionReminder struct {
	Reminder       time.Time `json:"reminder" required:"true" doc:"When the reminder fires; the zero timestamp for a relative reminder that has no base date."`
	RelativePeriod int64     `json:"relative_period" required:"true" doc:"Seconds relative to relative_to; negative is before."`
	RelativeTo     string    `json:"relative_to" required:"true" doc:"The date the period is relative to (due_date, start_date, end_date), or empty for an absolute reminder."`
}

// TaskCompletionRestoreState is the occurrence state a completion restore puts back (the record's
// restore) and the shape of the state the completion left (its expected, plus the project).
type TaskCompletionRestoreState struct {
	Done                   bool                     `json:"done" required:"true" doc:"Whether the task is done."`
	DoneAt                 time.Time                `json:"done_at" required:"true" doc:"The done timestamp; the zero timestamp when unset."`
	DueDate                time.Time                `json:"due_date" required:"true" doc:"The due date; the zero timestamp when unset."`
	StartDate              time.Time                `json:"start_date" required:"true" doc:"The start date; the zero timestamp when unset."`
	EndDate                time.Time                `json:"end_date" required:"true" doc:"The end date; the zero timestamp when unset."`
	Description            string                   `json:"description" required:"true" doc:"The complete HTML description, checklist included; empty string when none."`
	Reminders              []TaskCompletionReminder `json:"reminders" required:"true" nullable:"false" doc:"All reminders; an empty array when none."`
	RepeatsRRule           string                   `json:"repeats_rrule" required:"true" doc:"The exact stored recurrence rule text, DTSTART and COUNT included; empty when the task no longer repeats."`
	RepeatsFromCurrentDate bool                     `json:"repeats_from_current_date" required:"true" doc:"The stored from-current-date policy."`
}

// TaskCompletionExpected is the persisted state a completion left behind.
type TaskCompletionExpected struct {
	ProjectID int64 `json:"project_id" required:"true" doc:"The project the task was in. Guards the context; a restore never moves the task."`
	TaskCompletionRestoreState
}

// TaskCompletionRecord is what a v2 recurring completion returns (completion_undo) and what its
// Undo sends back (completion_restore): the state the server found and the state it left. It is
// not stored, signed or replayable: a restore is applied only while the task still matches Expected.
type TaskCompletionRecord struct {
	TaskID   int64                      `json:"task_id" required:"true" doc:"The task the completion was recorded for; must equal the task in the URL."`
	Expected TaskCompletionExpected     `json:"expected" required:"true" doc:"The persisted state the completion left; the restore is refused if the task differs now."`
	Restore  TaskCompletionRestoreState `json:"restore" required:"true" doc:"The open occurrence the server completed, as found under the write lock before completion."`
}

// restoredFields is the bounded mask a matched restore writes.
var restoredFields = []string{"description", "done", "due_date", "repeats", "repeats_from_current_date", "start_date", "end_date", "reminders"}

// zeroable keeps unset timestamps one spelling (the zero instant in UTC).
func zeroable(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at
}

func completionReminders(reminders []*TaskReminder) []TaskCompletionReminder {
	values := make([]TaskCompletionReminder, 0, len(reminders))
	for _, r := range reminders {
		values = append(values, TaskCompletionReminder{Reminder: zeroable(r.Reminder), RelativePeriod: r.RelativePeriod, RelativeTo: string(r.RelativeTo)})
	}
	return values
}

// completionStateOf copies a task's occurrence state, reminders included by value.
func completionStateOf(t *Task) *TaskCompletionRestoreState {
	return &TaskCompletionRestoreState{
		Done:                   t.Done,
		DoneAt:                 zeroable(t.DoneAt),
		DueDate:                zeroable(t.DueDate),
		StartDate:              zeroable(t.StartDate),
		EndDate:                zeroable(t.EndDate),
		Description:            t.Description,
		Reminders:              completionReminders(t.Reminders),
		RepeatsRRule:           t.Repeats,
		RepeatsFromCurrentDate: t.RepeatsFromCurrentDate,
	}
}

// completionPre is what beginOperation keeps for the Undo record: the pre-state, and the
// operation whose engine outcome says whether the completion actually advanced or ended the series.
type completionPre struct {
	state *TaskCompletionRestoreState
	op    *taskOperation
}

// endsSeries reports whether the engine's reason is the series genuinely ending (COUNT used up,
// UNTIL passed, or no occurrence left before UNTIL), as opposed to a refusal that leaves rule and
// dates alone.
func endsSeries(reason noNextReason) bool {
	return reason == reasonCountExhausted || reason == reasonUntilPassed || reason == reasonNoOccurrence
}

// attachCompletionUndo builds the Undo record of a recurring completion this write just
// performed: pre is the state captured under the lock before anything changed, stored the task
// reread in this transaction, so Expected holds what the database now has, at its precision.
func (t *Task) attachCompletionUndo(s *xorm.Session, pre *completionPre, stored *Task, completed bool) error {
	// A refused completion (rule outside the bounds, too long once written back, ...) leaves the
	// task done and unchanged: there is nothing to undo. Advancing reopens it; ending is COUNT or UNTIL.
	if pre == nil || !completed || (stored.Done && !endsSeries(pre.op.reason)) {
		return nil
	}
	reminders, err := getRemindersForTasks(s, []int64{stored.ID})
	if err != nil {
		return err
	}
	stored.Reminders = reminders
	t.operation().undo = &TaskCompletionRecord{
		TaskID:   stored.ID,
		Expected: TaskCompletionExpected{ProjectID: stored.ProjectID, TaskCompletionRestoreState: *completionStateOf(stored)},
		Restore:  *pre.state,
	}
	return nil
}

// sameSecond compares timestamps at the precision the database stores.
func sameSecond(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && b.IsZero()
	}
	return a.Unix() == b.Unix()
}

func sortedReminders(values []TaskCompletionReminder) []TaskCompletionReminder {
	sorted := slices.Clone(values)
	slices.SortFunc(sorted, func(x, y TaskCompletionReminder) int {
		if c := x.Reminder.Compare(y.Reminder); c != 0 {
			return c
		}
		if x.RelativePeriod != y.RelativePeriod {
			if x.RelativePeriod < y.RelativePeriod {
				return -1
			}
			return 1
		}
		switch {
		case x.RelativeTo < y.RelativeTo:
			return -1
		case x.RelativeTo > y.RelativeTo:
			return 1
		}
		return 0
	})
	return sorted
}

func sameReminders(a, b []TaskCompletionReminder) bool {
	a, b = sortedReminders(a), sortedReminders(b)
	return slices.EqualFunc(a, b, func(x, y TaskCompletionReminder) bool {
		return sameSecond(x.Reminder, y.Reminder) && x.RelativePeriod == y.RelativePeriod && x.RelativeTo == y.RelativeTo
	})
}

// matches reports whether the locked, persisted task is still what the completion left.
func (e *TaskCompletionExpected) matches(stored *Task, reminders []*TaskReminder) bool {
	return e.ProjectID == stored.ProjectID &&
		e.Done == stored.Done &&
		sameSecond(e.DoneAt, stored.DoneAt) &&
		sameSecond(e.DueDate, stored.DueDate) &&
		sameSecond(e.StartDate, stored.StartDate) &&
		sameSecond(e.EndDate, stored.EndDate) &&
		e.Description == stored.Description &&
		e.RepeatsRRule == stored.Repeats &&
		e.RepeatsFromCurrentDate == stored.RepeatsFromCurrentDate &&
		sameReminders(e.Reminders, completionReminders(reminders))
}

// RestoreCompletion puts back the occurrence a v2 recurring completion advanced or ended, in one
// write under the task's write lock. It compares the persisted task with the record's Expected
// state first and refuses with ErrTaskCompletionRestoreConflict, changing nothing, when anything
// relevant differs. On a match only the occurrence fields are written, starting from the locked
// row, so unrelated edits made since survive; the rule comes back exactly (COUNT and DTSTART
// included) and the completion is not run again. The caller authorised the write (CanUpdate).
func (t *Task) RestoreCompletion(s *xorm.Session, a web.Auth, rec *TaskCompletionRecord) error {
	if rec.TaskID != t.ID {
		return ErrInvalidData{Message: "completion_restore.task_id does not match the task."}
	}
	restore := &rec.Restore
	if restore.Done || restore.RepeatsRRule == "" {
		return ErrInvalidData{Message: "completion_restore.restore must describe an open recurring task."}
	}
	opt, err := validateRRuleSyntax(restore.RepeatsRRule)
	if err != nil {
		return err
	}
	// The record is unsigned: check its reminders as any other write does.
	reminderChecks := make([]*TaskReminder, 0, len(restore.Reminders))
	for _, r := range restore.Reminders {
		reminderChecks = append(reminderChecks, &TaskReminder{RelativePeriod: r.RelativePeriod, RelativeTo: ReminderRelation(r.RelativeTo)})
	}
	if err := updateRelativeReminderDates(&Task{ID: t.ID, Reminders: reminderChecks}, nil); err != nil {
		return err
	}

	tasks, views, err := lockViewsAndTasksForWrite(s, a, []int64{t.ID})
	if err != nil {
		return err
	}
	stored := tasks[t.ID]
	reminders, err := getRemindersForTasks(s, []int64{t.ID})
	if err != nil {
		return err
	}
	if !rec.Expected.matches(&stored, reminders) {
		return ErrTaskCompletionRestoreConflict{TaskID: t.ID}
	}

	// A rule the creation policy rejects only comes back if the task still holds it.
	if rrulePolicyRejects(opt) && restore.RepeatsRRule != stored.Repeats {
		return ErrInvalidData{Message: "Invalid RRULE: sub-daily frequencies cannot be combined with BY* components"}
	}

	restored := stored
	restored.Done, restored.DueDate, restored.StartDate, restored.EndDate = false, restore.DueDate, restore.StartDate, restore.EndDate
	restored.Description, restored.Repeats, restored.RepeatsFromCurrentDate = restore.Description, restore.RepeatsRRule, restore.RepeatsFromCurrentDate
	restored.Reminders = make([]*TaskReminder, 0, len(restore.Reminders))
	for _, r := range restore.Reminders {
		restored.Reminders = append(restored.Reminders, &TaskReminder{TaskID: t.ID, Reminder: r.Reminder, RelativePeriod: r.RelativePeriod, RelativeTo: ReminderRelation(r.RelativeTo)})
	}
	restored.op = &taskOperation{restore: restore}
	if err := restored.updateSingleTaskInViews(s, a, restoredFields, stored, views, nil); err != nil {
		return err
	}
	// The ordinary populated task (identifier, associations), as the caller may read it.
	populated := &Task{ID: t.ID}
	if err := populated.ReadOne(s, a); err != nil {
		return err
	}
	*t = *populated
	return nil
}

// relativeReminderDates computes the task's relative reminders in zone, except on a matched
// completion restore: Undo puts back the captured instants, which the acting user's zone would shift.
func relativeReminderDates(task *Task, zone *time.Location) error {
	if task.op != nil && task.op.restore != nil {
		return nil
	}
	return updateRelativeReminderDates(task, zone)
}

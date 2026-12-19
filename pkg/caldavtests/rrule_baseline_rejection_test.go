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

package caldavtests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/caldav"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Mission 1 CalDAV baseline, negative half. A calendar whose task components carry EXDATE, RDATE or
// RECURRENCE-ID is refused whole (403, DAV:error with CALDAV:valid-calendar-object-resource) before
// anything is selected or stored. Every refusal below has a stable case ID and is mapped to a
// successful control that differs from it only in the refused element.

const (
	rbRejectUID  = "uid-caldav-test" // fixture task 40, the update target
	rbRelTarget  = "uid-caldav-test-parent-task-2"
	rbSeedRule   = "FREQ=WEEKLY;INTERVAL=2;COUNT=10;BYDAY=MO,WE"
	rbSeedLabel  = "seed-label"
	rbOKResource = "valid-calendar-object-resource"
)

// The mutation every request in this file carries: a title, a due date, a label, an absolute alarm and a
// parent relation. A refusal must apply none of it; a control must apply all of it.
func rbMutationLines() []string {
	return []string{
		"CATEGORIES:" + rejectLabel,
		"RELATED-TO;RELTYPE=PARENT:" + rbRelTarget,
		"BEGIN:VALARM", "TRIGGER;VALUE=DATE-TIME:20300105T090000Z", "ACTION:DISPLAY", "DESCRIPTION:Reject set", "END:VALARM",
	}
}

func rbTodo(uid string, extra ...string) string {
	return rawTodo(uid, append(rbMutationLines(), extra...)...)
}

// rbPlace builds the calendar for a uid with prop in the refused position, or, when prop is empty, the
// control: the same calendar with only that element absent.
type rbPlace func(uid, prop string) string

func rbOne(uid, prop string) string {
	if prop == "" {
		return rawCalendar(rbTodo(uid))
	}
	return rawCalendar(rbTodo(uid, prop))
}

// A valid first task followed by a different VTODO that carries the property.
func rbLater(uid, prop string) string {
	later := rawTodo(uid + "-later")
	if prop != "" {
		later = rawTodo(uid+"-later", prop)
	}
	return rawCalendar(rbTodo(uid), later)
}

// An exception shares its master's UID. Without the RECURRENCE-ID the exception is a second master
// component, so the control has the same two-component shape.
func rbPair(masterFirst bool) rbPlace {
	return func(uid, prop string) string {
		master := rbTodo(uid)
		exception := rbTodo(uid)
		if prop != "" {
			exception = rbTodo(uid, prop)
		}
		if masterFirst {
			return rawCalendar(master, exception)
		}
		return rawCalendar(exception, master)
	}
}

const rbZone = "BEGIN:VTIMEZONE\r\nTZID:Test/Zone\r\n" +
	"BEGIN:STANDARD\r\nDTSTART:19701101T020000\r\nTZOFFSETFROM:-0400\r\nTZOFFSETTO:-0500\r\nRDATE:19711107T020000\r\nEND:STANDARD\r\n" +
	"END:VTIMEZONE\r\n"

// The same VTIMEZONE, with its observance RDATE, in the refusal and in the control.
func rbZoned(uid, prop string) string {
	if prop == "" {
		return rawCalendar(rbZone, rbTodo(uid))
	}
	return rawCalendar(rbZone, rbTodo(uid, prop))
}

type rbNegative struct {
	id, desc, prop string
	shape          string
}

// The control families. A family is a body shape; each negative maps to one by ID.
var rbShapes = map[string]rbPlace{
	"C01-single": rbOne, "C02-later-vtodo": rbLater, "C03-master-first": rbPair(true),
	"C04-exception-first": rbPair(false), "C05-timezone-rdate": rbZoned,
}

var rbNegatives = []rbNegative{
	{"N01", "EXDATE", "EXDATE:20300112T100000Z", "C01-single"},
	{"N02", "EXDATE with VALUE=DATE", "EXDATE;VALUE=DATE:20300112", "C01-single"},
	{"N03", "EXDATE with TZID", "EXDATE;TZID=America/New_York:20300112T050000", "C01-single"},
	{"N04", "empty EXDATE", "EXDATE:", "C01-single"},
	{"N05", "RDATE", "RDATE:20300119T100000Z", "C01-single"},
	{"N06", "RDATE with VALUE=DATE", "RDATE;VALUE=DATE:20300119", "C01-single"},
	{"N07", "empty RDATE", "RDATE:", "C01-single"},
	{"N08", "RECURRENCE-ID", "RECURRENCE-ID:20300105T100000Z", "C01-single"},
	{"N09", "empty RECURRENCE-ID", "RECURRENCE-ID:", "C01-single"},
	{"N10", "detached instance only", "RECURRENCE-ID;RANGE=THISANDFUTURE:20300112T100000Z", "C01-single"},
	{"N11", "lower-case property name", "rdate:20300119T100000Z", "C01-single"},
	{"N12", "EXDATE in a later VTODO", "EXDATE:20300112T100000Z", "C02-later-vtodo"},
	{"N13", "RDATE in a later VTODO", "RDATE:20300119T100000Z", "C02-later-vtodo"},
	{"N14", "RECURRENCE-ID in a later VTODO", "RECURRENCE-ID:20300112T100000Z", "C02-later-vtodo"},
	{"N15", "master then exception", "RECURRENCE-ID:20300112T100000Z", "C03-master-first"},
	{"N16", "exception then master", "RECURRENCE-ID:20300112T100000Z", "C04-exception-first"},
	{"N17", "task RDATE beside a VTIMEZONE observance RDATE", "RDATE:20300119T100000Z", "C05-timezone-rdate"},
}

// rbControlOf is the explicit map from every negative case ID to its successful control family. A
// control family is run under the negative's own operation and route (create/update, object/collection),
// with the same credentials, so the control ID of a case is "<family>@<variant>".
var rbControlOf = map[string]string{
	"N01": "C01-single", "N02": "C01-single", "N03": "C01-single", "N04": "C01-single", "N05": "C01-single",
	"N06": "C01-single", "N07": "C01-single", "N08": "C01-single", "N09": "C01-single", "N10": "C01-single",
	"N11": "C01-single", "N12": "C02-later-vtodo", "N13": "C02-later-vtodo", "N14": "C02-later-vtodo",
	"N15": "C03-master-first", "N16": "C04-exception-first", "N17": "C05-timezone-rdate",
}

type rbVariant struct {
	op, route string // op: create|update; route: object|collection
}

func (v rbVariant) String() string { return v.op + "-" + v.route }

var rbVariants = []rbVariant{{"create", "object"}, {"create", "collection"}, {"update", "object"}, {"update", "collection"}}

func (v rbVariant) uid() string {
	if v.op == "update" {
		return rbRejectUID
	}
	return "reject-set-fresh"
}

func (v rbVariant) path() string {
	if v.route == "collection" {
		return "/dav/projects/36"
	}
	return "/dav/projects/36/" + v.uid() + ".ics"
}

func (v rbVariant) successStatus() int {
	if v.op == "create" {
		return http.StatusCreated
	}
	return http.StatusNoContent
}

// The control's equivalence with its negatives is checked, not asserted in prose: the shape, route,
// operation, credentials and intended mutation are identical, and the bodies differ only by the refused line.
func TestRRuleBaselineRejectionControlMapping(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range rbNegatives {
		require.False(t, seen[n.id], "duplicate negative ID %s", n.id)
		seen[n.id] = true
		family, mapped := rbControlOf[n.id]
		require.True(t, mapped, "negative %s has no mapped control", n.id)
		assert.Equal(t, n.shape, family, "%s: the control family is the negative's own body shape", n.id)
		place, ok := rbShapes[family]
		require.True(t, ok, "%s: control family %s is not defined", n.id, family)

		refused, control := place("uid", n.prop), place("uid", "")
		assert.NotEqual(t, refused, control, "%s: the refusal differs from its control", n.id)
		assert.Equal(t, control, strings.Replace(refused, n.prop+"\r\n", "", 1),
			"%s: the control is the refusal with only the refused element removed", n.id)
		assert.NotContains(t, control, "RDATE:19711107T020000\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nBEGIN:VTODO\r\nUID:uid\r\nDTSTAMP:20300101T000000Z\r\nSUMMARY:Reject set\r\nDUE:20300105T100000Z\r\nCATEGORIES:"+rejectLabel+"\r\nRDATE:",
			"%s: the control carries no task-level RDATE", n.id)
		t.Logf("control map: %s (%s) -> %s, run under each of create/update x object/collection", n.id, n.desc, family)
	}
	assert.Len(t, rbControlOf, len(rbNegatives), "no mapping without a negative")
	// A control serves several negatives only where those inputs are equivalent: the single-task
	// refusals share one body shape, one route and one operation per variant, and differ only in which
	// recurrence-set property they add. The VTIMEZONE, later-VTODO and exception shapes each have their own.
	families := map[string]int{}
	for _, f := range rbControlOf {
		families[f]++
	}
	keys := make([]string, 0, len(families))
	for k := range families {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("control family %s serves %d negatives", k, families[k])
	}
}

// rbTables are the tables whose row counts must not move on a refusal, so an orphaned label, reminder,
// relation or bucket row is as visible as a task.
var rbTables = []string{"tasks", "labels", "label_tasks", "task_reminders", "task_relations", "task_buckets", "task_positions", "task_assignees"}

type rbSnapshot struct {
	ID      int64 // the task's numeric ID: a replaced row under the same UID is a different task
	Task    taskState
	Counts  map[string]int64
	Labels  []string
	Remind  []string
	Related []string
	Hex     string
	Percent float64
	Start   int64
	End     int64
	Prior   int64
	Fav     int64
}

func rbSnap(t *testing.T, uid string, withTask bool) rbSnapshot {
	t.Helper()
	snap := rbSnapshot{Counts: map[string]int64{}}
	s := db.NewSession()
	defer s.Close()
	for _, table := range rbTables {
		n, err := s.Table(table).Count()
		require.NoError(t, err)
		snap.Counts[table] = n
	}
	if !withTask {
		return snap
	}
	task := storedTask(t, uid)
	snap.ID = task.ID
	snap.Task = stateOf(t, uid)
	for _, l := range task.Labels {
		snap.Labels = append(snap.Labels, l.Title)
	}
	for _, r := range task.Reminders {
		snap.Remind = append(snap.Remind, r.Reminder.UTC().Format("20060102T150405Z")+"/"+strconv.FormatInt(r.RelativePeriod, 10)+string(r.RelativeTo))
	}
	for kind, rel := range task.RelatedTasks {
		for _, r := range rel {
			snap.Related = append(snap.Related, string(kind)+":"+strconv.FormatInt(r.ID, 10))
		}
	}
	sort.Strings(snap.Labels)
	sort.Strings(snap.Remind)
	sort.Strings(snap.Related)
	snap.Hex, snap.Percent, snap.Start, snap.End, snap.Prior = task.HexColor, task.PercentDone, task.StartDate.Unix(), task.EndDate.Unix(), task.Priority
	return snap
}

// rbSeedUpdateFixture gives fixture task 40 something of every kind to lose: an API-owned recurrence,
// an extra label, an absolute reminder and an ordinary relation.
func rbSeedUpdateFixture(t *testing.T) {
	t.Helper()
	task := zoneTaskByUID(t, rbRejectUID)
	rule := rbSeedRule
	task.RepeatsText = &rule
	task.Reminders = []*models.TaskReminder{{Reminder: task.DueDate.Add(-2 * 3600 * 1e9)}}
	s := db.NewSession()
	defer s.Close()
	require.NoError(t, task.Update(s, &testuser15))
	label := &models.Label{Title: rbSeedLabel, CreatedByID: testuser15.ID}
	_, err := s.Insert(label)
	require.NoError(t, err)
	for _, row := range []any{
		&models.LabelTask{TaskID: 40, LabelID: label.ID},
		&models.TaskRelation{TaskID: 40, OtherTaskID: 41, RelationKind: models.RelationKindParenttask, CreatedByID: testuser15.ID},
		&models.TaskRelation{TaskID: 41, OtherTaskID: 40, RelationKind: models.RelationKindSubtask, CreatedByID: testuser15.ID},
	} {
		_, err = s.Insert(row)
		require.NoError(t, err)
	}
	require.NoError(t, s.Commit())

	seeded := rbSnap(t, rbRejectUID, true)
	require.NotEmpty(t, seeded.Task.Repeats, "an API-owned rule")
	require.GreaterOrEqual(t, len(seeded.Labels), 2, "labels: %v", seeded.Labels)
	require.Len(t, seeded.Remind, 1, "a reminder")
	require.NotEmpty(t, seeded.Related, "a relation")
}

// rbAssertRefusal is the whole refusal contract for one response.
func rbAssertRefusal(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	assertDAVError(t, rec, calName(rbOKResource)) // 403, application/xml; charset=utf-8, DAV error, by namespace and local name
	assert.Empty(t, rec.Header().Values("ETag"), "a refusal carries no validator")
	assert.Empty(t, rec.Header().Values("Location"))
	assert.NotContains(t, rec.Body.String(), "VCALENDAR", "and no representation")
}

// rbAssertControlApplied reads the control's intended mutation back over CalDAV.
func rbAssertControlApplied(t *testing.T, e *echo.Echo, v rbVariant, family string) {
	t.Helper()
	body := getBody(t, e, "/dav/projects/36/"+v.uid()+".ics")
	p := rbVTodo(t, body, v.uid())
	assert.Equal(t, []string{"Reject set"}, p["SUMMARY"])
	assert.Equal(t, []string{"20300105T100000Z"}, p["DUE"])
	assert.Equal(t, []string{rejectLabel}, p["CATEGORIES"], "the label replaced the seeded labels")
	assert.Equal(t, []string{rbRelTarget}, p["RELATED-TO;RELTYPE=PARENT"], "a PARENT relation to the requested UID")
	assert.Equal(t, []string{rbRelTarget}, p["RELATED-TO"], "and no other relation")
	assert.Contains(t, body, "TRIGGER;VALUE=DATE-TIME:20300105T090000Z")
	if v.op == "update" {
		// caldav-rrule-omit: the control carries no RRULE, so the accepted PUT removes the seeded rule.
		assert.Empty(t, p["RRULE"], "the omitted recurrence is no longer rendered")
		assert.Empty(t, zoneTaskByUID(t, rbRejectUID).Repeats, "the accepted PUT removed the omitted rule")
	}
	if family == "C02-later-vtodo" {
		db.AssertMissing(t, "tasks", map[string]interface{}{"uid": v.uid() + "-later"})
	}
}

// rbAssertPlainControlApplied reads back a control that carries only a title and a due date: the
// omitted relations, alarms and recurrence are replaced by nothing (caldav-rrule-omit), while an update
// keeps the seeded labels (an absent CATEGORIES leaves them alone).
func rbAssertPlainControlApplied(t *testing.T, e *echo.Echo, v rbVariant, later bool) {
	t.Helper()
	body := getBody(t, e, "/dav/projects/36/"+v.uid()+".ics")
	p := rbVTodo(t, body, v.uid())
	assert.Equal(t, []string{"Reject set"}, p["SUMMARY"])
	assert.Equal(t, []string{"20300105T100000Z"}, p["DUE"], "the requested due date")
	if v.op == "update" {
		require.Len(t, p["CATEGORIES"], 1, "an update that omits CATEGORIES keeps the stored labels")
		assert.Contains(t, strings.Split(p["CATEGORIES"][0], ","), rbSeedLabel)
	} else {
		assert.Empty(t, p["CATEGORIES"], "no label was requested")
	}
	assert.Empty(t, p["RELATED-TO"], "no relation was requested")
	assert.NotContains(t, body, "BEGIN:VALARM", "no alarm was requested")
	assert.Empty(t, p["RRULE"], "no recurrence was requested")
	if later {
		db.AssertMissing(t, "tasks", map[string]interface{}{"uid": v.uid() + "-later"})
	}
}

// Every negative, on object and collection routes, as creation and as update: a refusal leaves every
// row exactly as it was, and its mapped control succeeds with the intended mutation read back.
func TestRRuleBaselineRejectsAndControlsAreAtomic(t *testing.T) {
	for _, n := range rbNegatives {
		for _, v := range rbVariants {
			t.Run(n.id+"/"+v.String()+" "+n.desc, func(t *testing.T) {
				e := setupTestEnv(t)
				family := rbControlOf[n.id]
				place := rbShapes[family]
				if v.op == "update" {
					rbSeedUpdateFixture(t)
				}
				before := rbSnap(t, v.uid(), v.op == "update")

				rec := caldavPUT(t, e, v.path(), place(v.uid(), n.prop))
				rbAssertRefusal(t, rec)
				assert.Equal(t, before, rbSnap(t, v.uid(), v.op == "update"), "a refused %s (same task ID included) leaves tasks, recurrence, labels, reminders and relations as they were", v.op)
				if v.op == "create" {
					assert.Equal(t, http.StatusNotFound, caldavGET(t, e, "/dav/projects/36/"+v.uid()+".ics").Code)
					db.AssertMissing(t, "tasks", map[string]interface{}{"uid": v.uid() + "-later"})
				}

				// Control "<family>@<variant>": the same request without the refused element.
				rec = caldavPUT(t, e, v.path(), place(v.uid(), ""))
				require.Equal(t, v.successStatus(), rec.Code, "control %s@%s: %s", family, v, rec.Body.String())
				rbAssertControlApplied(t, e, v, family)
				if v.op == "update" {
					assert.Equal(t, before.ID, rbSnap(t, v.uid(), true).ID, "the accepted update changed the same task row")
				}
			})
		}
	}
}

// rbAssertInheritedJSON403 pins the 403 a syntax error or an unparseable value has always had: JSON, not the
// recurrence-specific DAV error.
func rbAssertInheritedJSON403(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, rec.Code, "Body:\n%s", rec.Body.String())
	assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "content type %q", rec.Header().Get("Content-Type"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "Body:\n%s", rec.Body.String())
	assert.InDelta(t, 0.0, body["code"], 0.0001)
	assert.Equal(t, "forbidden", body["message"])
}

// A calendar refused for a recurrence set is refused before any other content error of the same body can
// change the answer, and the size and parameter limits still win. Every case has its other error
// alone as a baseline and a successful supported mutation, on the same route and operation, as control.
func TestRRuleBaselineRejectionPrecedence(t *testing.T) {
	huge := strings.Repeat("a", caldav.MaxVCalendarSize)
	var params strings.Builder
	params.WriteString("X-TEST")
	for i := range caldav.MaxPropertyParameters + 1 {
		params.WriteString(";P" + strconv.Itoa(i) + "=v")
	}
	emptySummary := func(body string) string { return strings.Replace(body, "SUMMARY:Reject set", "SUMMARY:", 1) }

	type pcase struct {
		id                 string
		combined, baseline func(uid string) string // an unsupported property plus another error, and that error alone
		control            func(uid string) string // the request without the refused element: a successful supported mutation
		wantStatus         int                     // the status of the combined request
		baselineJSON       bool                    // the other error alone is the inherited JSON 403
		combinedDAV        bool                    // the combined answer is the recurrence refusal, as DAV XML
		combinedJSON       bool                    // the combined answer keeps the inherited JSON 403
		// An update with an empty summary is accepted on its own and keeps the stored title, so its
		// baseline must succeed (204) on a fresh equivalent fixture.
		updateBaselineOK bool
	}
	plain := func(u string) string { return rawCalendar(rawTodo(u)) }
	cases := []pcase{
		{id: "P1 oversized body", control: plain, wantStatus: http.StatusRequestEntityTooLarge,
			combined: func(u string) string { return rawCalendar(rawTodo(u, "EXDATE:20300112T100000Z", "DESCRIPTION:"+huge)) },
			baseline: func(u string) string { return rawCalendar(rawTodo(u, "DESCRIPTION:"+huge)) }},
		{id: "P2 too many parameters", control: plain, wantStatus: http.StatusBadRequest,
			combined: func(u string) string { return rawCalendar(rawTodo(u, "RDATE:20300119T100000Z", params.String()+":v")) },
			baseline: func(u string) string { return rawCalendar(rawTodo(u, params.String()+":v")) }},
		{id: "P3 oversized beats an unsupported later VTODO", control: func(u string) string { return rawCalendar(rawTodo(u), rawTodo(u+"-later")) }, wantStatus: http.StatusRequestEntityTooLarge,
			combined: func(u string) string {
				return rawCalendar(rawTodo(u, "DESCRIPTION:"+huge), rawTodo(u+"-later", "RECURRENCE-ID:20300112T100000Z"))
			},
			baseline: func(u string) string { return rawCalendar(rawTodo(u, "DESCRIPTION:"+huge)) }},
		{id: "P4 malformed calendar syntax", control: plain, wantStatus: http.StatusForbidden, baselineJSON: true, combinedJSON: true,
			combined: func(u string) string {
				return rawCalendar(rawTodo(u, "EXDATE:20300112T100000Z", "THIS LINE HAS NO COLON"))
			},
			baseline: func(u string) string { return rawCalendar(rawTodo(u, "THIS LINE HAS NO COLON")) }},
		{id: "P5 unparseable priority", control: plain, wantStatus: http.StatusForbidden, baselineJSON: true, combinedDAV: true,
			combined: func(u string) string { return rawCalendar(rawTodo(u, "EXDATE:20300112T100000Z", "PRIORITY:high")) },
			baseline: func(u string) string { return rawCalendar(rawTodo(u, "PRIORITY:high")) }},
		{id: "P6 empty summary", control: plain, wantStatus: http.StatusForbidden, combinedDAV: true, updateBaselineOK: true,
			combined: func(u string) string { return emptySummary(rawCalendar(rawTodo(u, "RDATE:20300119T100000Z"))) },
			baseline: func(u string) string { return emptySummary(rawCalendar(rawTodo(u))) }},
	}

	for _, c := range cases {
		for _, v := range rbVariants {
			t.Run(c.id+"/"+v.String(), func(t *testing.T) {
				e := setupTestEnv(t)
				if v.op == "update" {
					rbSeedUpdateFixture(t)
				}
				isUpdate := v.op == "update"
				before := rbSnap(t, v.uid(), isUpdate)

				combined := caldavPUT(t, e, v.path(), c.combined(v.uid()))
				require.Equal(t, c.wantStatus, combined.Code, "combined: %s", combined.Body.String())
				switch {
				case c.combinedJSON:
					rbAssertInheritedJSON403(t, combined)
				case c.combinedDAV:
					rbAssertRefusal(t, combined)
				}
				assert.Equal(t, before, rbSnap(t, v.uid(), isUpdate), "the refused request changes nothing")

				// Baseline: the other error alone.
				if c.updateBaselineOK && isUpdate {
					fresh := setupTestEnv(t)
					rbSeedUpdateFixture(t)
					id := rbSnap(t, v.uid(), true).ID
					rec := caldavPUT(t, fresh, v.path(), c.baseline(v.uid()))
					require.Equal(t, http.StatusNoContent, rec.Code, "an update with only an empty summary is accepted: %s", rec.Body.String())
					got := rbVTodo(t, getBody(t, fresh, "/dav/projects/36/"+v.uid()+".ics"), v.uid())
					assert.Equal(t, []string{"Title Caldav Test"}, got["SUMMARY"], "and keeps the stored title")
					assert.Equal(t, []string{"20300105T100000Z"}, got["DUE"], "while the requested due date was applied (the fixture starts at 20230301T150000Z)")
					assert.Equal(t, id, rbSnap(t, v.uid(), true).ID)
				} else {
					base := caldavPUT(t, e, v.path(), c.baseline(v.uid()))
					assert.Equal(t, c.wantStatus, base.Code, "the other error alone gives the same status: %s", base.Body.String())
					if c.baselineJSON {
						rbAssertInheritedJSON403(t, base)
					} else if c.id == "P6 empty summary" {
						rbAssertRefusal(t, base) // an empty summary on create is a DAV valid-calendar-object-resource refusal
					}
					assert.Equal(t, before, rbSnap(t, v.uid(), isUpdate), "and changes nothing")
				}

				// Control: a supported mutation on the same route and operation succeeds.
				rec := caldavPUT(t, e, v.path(), c.control(v.uid()))
				require.Equal(t, v.successStatus(), rec.Code, "control %s@%s: %s", c.id, v, rec.Body.String())
				rbAssertPlainControlApplied(t, e, v, strings.Contains(c.id, "later"))
				if isUpdate {
					assert.Equal(t, before.ID, rbSnap(t, v.uid(), true).ID, "the control changed the same task row")
				}
			})
		}
	}
}

// The pinned parser accepts a complete VTODO with no outer END:VCALENDAR, which is why the precedence
// cases above use a malformed content line, not a truncation, as their syntax error.
func TestRRuleBaselineMissingEndVCalendarIsAccepted(t *testing.T) {
	e := setupTestEnv(t)
	const uid = "rb-truncated"
	body := strings.TrimSuffix(rawCalendar(rawTodo(uid)), "END:VCALENDAR\r\n")
	rec := caldavPUT(t, e, "/dav/projects/36/"+uid+".ics", body)
	require.Equal(t, http.StatusCreated, rec.Code, "Body:\n%s", rec.Body.String())
	assert.Equal(t, []string{"Reject set"}, rbVTodo(t, getBody(t, e, "/dav/projects/36/"+uid+".ics"), uid)["SUMMARY"])
}

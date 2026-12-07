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
	"strings"

	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"

	ics "github.com/arran4/golang-ical"
)

// rruleOwnership is how an incoming VTODO carried its RRULE: omitted, valid, explicitly empty or
// unreadable. The decision is made once at ingestion from the property as parsed (so an empty
// value stays distinct from a missing property) and travels with the ParsedTodo; which stored rule
// it applies to is decided by the model under the task's write lock.
type rruleOwnership struct {
	intent models.CalDAVRuleIntent
}

// classifyRRule finds the RRULE property case-insensitively, checks its original value (before any
// normalisation can erase an empty or zero COUNT) and logs an unreadable rule once.
func classifyRRule(vTodo *ics.VTodo, uid string) rruleOwnership {
	present, value := false, ""
	for _, p := range vTodo.UnknownPropertiesIANAProperties() {
		if strings.EqualFold(p.IANAToken, "RRULE") {
			present, value = true, p.Value
			break
		}
	}
	intent := models.ClassifyCalDAVRRule(present, value)
	if intent.Kind == models.CalDAVRuleUnreadable {
		log.Debugf("[CalDAV] Ignoring unparseable RRULE %q on incoming task %q", value, uid)
	}
	return rruleOwnership{intent: intent}
}

// createRule is the rule a new task starts with: only an accepted rule establishes recurrence.
func (o rruleOwnership) createRule() string {
	if o.intent.Kind == models.CalDAVRuleValid {
		return o.intent.Rule
	}
	return ""
}

// apply hands the decision to the model, which resolves it under the write lock before Update.
func (o rruleOwnership) apply(stored *models.Task) { stored.SetCalDAVRuleIntent(o.intent) }

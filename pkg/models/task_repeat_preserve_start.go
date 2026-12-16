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

import "github.com/kentonium3/rrule-go"

// storedRuleText is the text a rule is written back as after a completion rewrites it (a COUNT
// decrement) and the text the column-length guards measure. It is the parsed option's own String:
// a DTSTART the stored rule carries (a CalDAV client's, or an older row's) is kept, in the
// two-line form parseRuleText reads, so the anchor and the rule's read-only status survive.
// Without a DTSTART it is exactly RRuleString, the spelling every other write stores.
func storedRuleText(opt *rrule.ROption) string {
	return opt.String()
}

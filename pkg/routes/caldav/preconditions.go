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
	"net/http"
	"strings"
)

// Empty list elements are tolerated up to 32 per combined field value. A
// present field without a tag is invalid; it can never become unconditional.
type resourceCondition struct {
	present  bool
	invalid  bool
	wildcard bool
	tags     []string
}

func parseResourceCondition(header http.Header) resourceCondition {
	c := resourceCondition{}
	fields := []string{}
	for key, values := range header {
		if strings.EqualFold(key, "If-Match") {
			c.present = true
			fields = append(fields, values...)
		}
	}
	if !c.present {
		return c
	}
	text := strings.Join(fields, ",")
	if strings.Trim(text, " \t") == "*" {
		c.wildcard = true
		return c
	}
	empty := 0
	members := 0
	for i := 0; i < len(text); {
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i == len(text) {
			break
		}
		if text[i] == ',' {
			empty++
			i++
			if empty > 32 {
				c.invalid = true
				return c
			}
			continue
		}
		weak := strings.HasPrefix(text[i:], "W/")
		if weak {
			i += 2
		}
		start := i
		if i >= len(text) || text[i] != '"' {
			c.invalid = true
			return c
		}
		i++
		for i < len(text) && text[i] != '"' {
			if text[i] < 0x21 || text[i] == 0x7f {
				c.invalid = true
				return c
			}
			i++
		}
		if i == len(text) {
			c.invalid = true
			return c
		}
		i++
		members++
		if !weak {
			c.tags = append(c.tags, text[start:i])
		}
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i < len(text) {
			if text[i] != ',' {
				c.invalid = true
				return c
			}
			i++
		}
	}
	if strings.HasSuffix(strings.TrimRight(text, " \t"), ",") {
		empty++
	}
	c.invalid = members == 0 || empty > 32
	return c
}

func (c resourceCondition) check(tag string, exists bool) error {
	if c.invalid {
		return ErrInvalidCalDAVCondition
	}
	if !c.present {
		return nil
	}
	if exists {
		if c.wildcard {
			return nil
		}
		for _, t := range c.tags {
			if t == tag {
				return nil
			}
		}
	}
	return ErrFalseCalDAVCondition
}

func conditionalRequest(request *http.Request, condition resourceCondition) *http.Request {
	if !condition.present || (request.Method != http.MethodPut && request.Method != http.MethodDelete) {
		return request
	}
	clone := request.Clone(request.Context())
	for key := range clone.Header {
		if strings.EqualFold(key, "If-Match") {
			delete(clone.Header, key)
		}
	}
	clone.Header["If-Match"] = []string{"*"}
	return clone
}

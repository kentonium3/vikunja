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
	"crypto/sha256"
	"fmt"

	"code.vikunja.io/api/pkg/models"
)

// Resource is one detached complete VCALENDAR and its strong validator.
// Its string content is immutable, so content, size and tag cannot drift apart.
type Resource struct {
	content string
	etag    string
}

// DeriveResource renders one non-nil hydrated task in its non-nil requested collection.
// Hydration and snapshot consistency belong to the caller; derivation performs no I/O.
func DeriveResource(project *models.ProjectWithTasksAndBuckets, task *models.TaskWithComments) Resource {
	content := GetCaldavTodosForTasks(project, []*models.TaskWithComments{task})
	return Resource{
		content: content,
		etag:    fmt.Sprintf("\"caldav-v1-%x\"", sha256.Sum256([]byte(content))),
	}
}

// Content returns the complete production-rendered resource bytes as an immutable string.
func (r Resource) Content() string {
	return r.content
}

// Size returns the byte length, including the VCALENDAR wrapper.
func (r Resource) Size() int64 {
	return int64(len(r.content))
}

// ETag returns the quoted strong validator of Content.
func (r Resource) ETag() string {
	return r.etag
}

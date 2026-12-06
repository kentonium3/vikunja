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

package apiv2

import (
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/web"

	"xorm.io/xorm"
)

// completionRestoreTask is the CObject of a v2 single-task update that carries completion_restore:
// the task, whose permission checks (CanUpdate included) and write response are the ordinary
// ones, with the model's conditional restore as its Update.
type completionRestoreTask struct {
	*models.Task
	record *models.TaskCompletionRecord
}

func (t *completionRestoreTask) Update(s *xorm.Session, a web.Auth) error {
	return t.RestoreCompletion(s, a, t.record)
}

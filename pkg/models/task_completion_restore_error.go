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
	"errors"
	"fmt"
	"net/http"

	"code.vikunja.io/api/pkg/web"
)

// ErrTaskCompletionRestoreConflict is returned when a completion restore finds the task no longer
// in the state the completion left it in, so restoring would overwrite newer work.
type ErrTaskCompletionRestoreConflict struct {
	TaskID int64
}

// IsErrTaskCompletionRestoreConflict checks if an error is an ErrTaskCompletionRestoreConflict.
func IsErrTaskCompletionRestoreConflict(err error) bool {
	var errTaskCompletionRestoreConflict ErrTaskCompletionRestoreConflict
	ok := errors.As(err, &errTaskCompletionRestoreConflict)
	return ok
}

func (err ErrTaskCompletionRestoreConflict) Error() string {
	return fmt.Sprintf("The task changed after completion; its previous state was not restored. [ID: %d]", err.TaskID)
}

// ErrCodeTaskCompletionRestoreConflict holds the unique world-error code of this error.
const ErrCodeTaskCompletionRestoreConflict = 4043

// HTTPError holds the http error description.
func (err ErrTaskCompletionRestoreConflict) HTTPError() web.HTTPError {
	return web.HTTPError{
		HTTPCode: http.StatusConflict,
		Code:     ErrCodeTaskCompletionRestoreConflict,
		Message:  "The task changed after completion; its previous state was not restored.",
	}
}

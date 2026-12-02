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
	"errors"
	"net/http"
	"strings"

	"code.vikunja.io/api/pkg/models"
	"github.com/samedi/caldav-go/errs"
)

var (
	ErrInvalidCalDAVCondition = errors.New("malformed CalDAV condition")
	ErrFalseCalDAVCondition   = errors.New("CalDAV condition did not match")
)

// Call only after normal authorization/concealment and validation. Infrastructure
// errors deliberately have no precondition status and retain their original path.
func caldavMutationErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrInvalidCalDAVCondition):
		return http.StatusBadRequest
	case errors.Is(err, ErrFalseCalDAVCondition):
		return http.StatusPreconditionFailed
	default:
		return 0
	}
}

// Both PUT entry points apply this before response.Write, even for byte-identical
// submissions: the persisted representation may normalize the submitted bytes.
func omitSuccessfulPUTETag(method string, status int, header http.Header) {
	if method != http.MethodPut || status < 200 || status >= 300 {
		return
	}
	for key := range header {
		if strings.EqualFold(key, "ETag") {
			delete(header, key)
		}
	}
}

// Normalize authorization lost between advisory discovery and locked recheck.
// Only mutation results use this translation; infrastructure errors pass through.
func caldavMutationError(err error) error {
	var forbidden models.ErrGenericForbidden
	var archived models.ErrProjectIsArchived
	if errors.As(err, &forbidden) || errors.As(err, &archived) {
		return errs.ForbiddenError
	}
	return err
}

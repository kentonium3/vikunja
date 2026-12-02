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
	"net/http/httptest"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WP05 adds these tests red-first in its own test files.
// Includes SuccessfulPUTOmitsETag/task, SuccessfulPUTOmitsETag/collection, and MalformedPresentCondition.

func TestMutationPolicySuccessfulPUTOmitsETag(t *testing.T) {
	for _, collection := range []bool{
		false,
		true,
	} {
		name := "task"
		if collection {
			name = "collection"
		}
		t.Run(name, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			uid := "wp04-put-policy"
			path := projectPath(36) + uid + ".ics"
			handler := TaskHandler
			params := taskParams(36, uid)
			if collection {
				path = projectPath(36)
				handler = ProjectHandler
				params = projectParams(36)
			}
			rec, err := callCaldavHandler(t, handler, caldavFilterUser, http.MethodPut, path, calendarWithTask(uid, ""), params)
			require.NoError(t, err)
			require.Equal(t, http.StatusCreated, rec.Code)
			require.True(t, taskWithUIDExists(t, uid))
			for key := range rec.Header() {
				assert.False(t, strings.EqualFold(key, "ETag"), "unexpected validator %s", key)
			}
			get, err := callCaldavHandler(t, TaskHandler, caldavFilterUser, http.MethodGet, projectPath(36)+uid+".ics", "", taskParams(36, uid))
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, get.Code)
			identical, err := callCaldavHandler(t, handler, caldavFilterUser, http.MethodPut, path, get.Body.String(), params)
			require.NoError(t, err)
			require.Equal(t, http.StatusCreated, identical.Code)
			for key := range identical.Header() {
				assert.False(t, strings.EqualFold(key, "ETag"), "byte-identical PUT advertised %s", key)
			}

		})
	}
}

func TestMutationPolicyMalformedPresentCondition(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	uid := "wp04-malformed"
	req := httptest.NewRequest(http.MethodPut, projectPath(36)+uid+".ics", strings.NewReader(calendarWithTask(uid, "")))
	req.Header["iF-mAtCh"] = []string{"* , \"tag\""}
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.Set("userBasicAuth", caldavFilterUser)
	c.SetPathValues(taskParams(36, uid))
	err := TaskHandler(c)
	requireHTTPStatus(t, http.StatusBadRequest, rec, err)
	assert.False(t, taskWithUIDExists(t, uid))
}

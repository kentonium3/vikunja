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
	"fmt"
	"net/http"
	"strings"
	"testing"

	caldav2 "code.vikunja.io/api/pkg/caldav"
	"code.vikunja.io/api/pkg/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewAuthorizationPrecedesConditions(t *testing.T) {
	e := setupTestEnv(t)
	for _, entry := range []string{"task", "collection", "delete"} {
		for _, project := range []int{3, 1, 36, 999999} {
			for _, condition := range []string{"*", `*, "bad"`} {
				t.Run(fmt.Sprintf("%s/%d/%s", entry, project, condition), func(t *testing.T) {
					path := fmt.Sprintf("/dav/projects/%d/missing-review.ics", project)
					method := http.MethodPut
					body := NewVTodo("missing-review", "must not persist").Build()
					if entry == "collection" {
						path = fmt.Sprintf("/dav/projects/%d/", project)
					}
					if entry == "delete" {
						method, body = http.MethodDelete, ""
					}
					headers := map[string]string{"Authorization": basicAuthHeader("user1", fixturePassword), "If-Match": condition}
					want := http.StatusPreconditionFailed
					if condition != "*" {
						want = http.StatusBadRequest
					}
					if project == 3 {
						want = http.StatusForbidden
					}
					if project == 36 || project == 999999 {
						want = http.StatusNotFound
					}
					rec := caldavRequest(t, e, method, path, body, headers)
					assert.Equal(t, want, rec.Code, rec.Body.String())
					if project == 36 {
						missingPath := strings.Replace(path, "/36/", "/999999/", 1)
						missing := caldavRequest(t, e, method, missingPath, body, headers)
						assert.Equal(t, missing.Body.String(), rec.Body.String(), "concealed and nonexistent projects must agree")
					}
				})
			}
		}
	}
	db.AssertMissing(t, "tasks", map[string]interface{}{"uid": "missing-review"})
}

func TestReviewRejectedTaskPUTConcealsProject(t *testing.T) {
	e := setupTestEnv(t)
	const uid = "rejected-concealment"
	parameters := strings.Repeat(";P=v", caldav2.MaxPropertyParameters+1)
	for _, tt := range []struct {
		name string
		body string
	}{
		{"oversized", NewVTodo(uid, strings.Repeat("a", caldav2.MaxVCalendarSize)).Build()},
		{"too-many-parameters", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VTODO\r\nUID:" + uid + "\r\nX-TEST" + parameters + ":v\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The default user can read project 36; user1 cannot.
			authorized := caldavRequest(t, e, http.MethodPut, "/dav/projects/36/"+uid+".ics", tt.body, nil)
			want := http.StatusBadRequest
			if tt.name == "oversized" {
				want = http.StatusRequestEntityTooLarge
			}
			require.Equal(t, want, authorized.Code, authorized.Body.String())
			headers := map[string]string{"Authorization": basicAuthHeader("user1", fixturePassword)}
			missing := caldavRequest(t, e, http.MethodPut, "/dav/projects/999999/"+uid+".ics", tt.body, headers)
			concealed := caldavRequest(t, e, http.MethodPut, "/dav/projects/36/"+uid+".ics", tt.body, headers)
			require.Equal(t, http.StatusNotFound, missing.Code)
			require.Equal(t, "Project not found", missing.Body.String())
			assert.Equal(t, missing.Code, concealed.Code)
			assert.Equal(t, missing.Header().Get("Content-Type"), concealed.Header().Get("Content-Type"))
			assert.Equal(t, missing.Body.String(), concealed.Body.String())
		})
	}
	db.AssertMissing(t, "tasks", map[string]interface{}{"uid": uid})
}

func TestReviewAbsentPUTValidatesVTODOFirst(t *testing.T) {
	e := setupTestEnv(t)
	for _, path := range []string{"/dav/projects/36/missing-review.ics", "/dav/projects/36/"} {
		for _, condition := range []string{"*", `*, "bad"`} {
			t.Run(path+condition, func(t *testing.T) {
				body := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nEND:VCALENDAR\r\n"
				control := caldavRequest(t, e, http.MethodPut, path, body, nil)
				rec := caldavRequest(t, e, http.MethodPut, path, body, map[string]string{"If-Match": condition})
				require.Equal(t, http.StatusBadRequest, control.Code, control.Body.String())
				assert.Equal(t, control.Code, rec.Code, rec.Body.String())
				assert.Equal(t, control.Body.String(), rec.Body.String())
			})
		}
	}
}

func TestStrongConditions(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, entry := range []string{"task", "collection"} {
			if method == http.MethodDelete && entry == "collection" {
				continue
			}
			for _, kind := range []string{"current", "list", "quoted-comma", "empty-members", "weak", "stale", "legacy", "wildcard", "malformed", "all-empty", "absent-wildcard", "absent-tag"} {
				t.Run(method+"/"+entry+"/"+kind, func(t *testing.T) {
					e := setupTestEnv(t)
					path := "/dav/projects/36/uid-caldav-test.ics"
					before := caldavGET(t, e, path)
					require.Equal(t, http.StatusOK, before.Code)
					tag := before.Header().Get("ETag")
					condition := tag
					want := http.StatusCreated
					if method == http.MethodDelete {
						want = http.StatusNoContent
					}
					switch kind {
					case "list":
						condition = `W/` + tag + `, "other", ` + tag
					case "quoted-comma":
						condition = `"other,tag", ` + tag
					case "empty-members":
						condition = `, ` + tag + `,,`
					case "weak":
						condition = `W/` + tag
						want = 412
					case "stale":
						condition = `"stale"`
						want = 412
					case "legacy":
						condition = `"40-123456"`
						want = 412
					case "wildcard":
						condition = "*"
					case "malformed":
						condition = `*, "other"`
						want = 400
					case "all-empty":
						condition = ", ,"
						want = 400
					case "absent-wildcard":
						condition = "*"
						path = "/dav/projects/36/absent-strong.ics"
						want = 412
					case "absent-tag":
						path = "/dav/projects/36/absent-strong.ics"
						want = 412
					}
					uid := "uid-caldav-test"
					if strings.Contains(kind, "absent-") {
						uid = "absent-strong"
					}
					putPath := path
					if entry == "collection" {
						putPath = "/dav/projects/36/"
					}
					body := ""
					if method == http.MethodPut {
						body = NewVTodo(uid, "changed title").Categories("rejected-label").Build()
					}
					rec := caldavRequest(t, e, method, putPath, body, map[string]string{"If-Match": condition})
					require.Equal(t, want, rec.Code, rec.Body.String())
					after := caldavGET(t, e, path)
					if want >= 400 && !strings.Contains(kind, "absent-") {
						assert.Equal(t, before.Body.String(), after.Body.String())
						control := caldavRequest(t, e, method, putPath, body, nil)
						assert.Less(t, control.Code, 300, control.Body.String())
					} else if strings.Contains(kind, "absent-") {
						assert.Equal(t, 404, after.Code)
					}
				})
			}
		}
	}
}

func TestStrongRepeatedHeaderFields(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			e := setupTestEnv(t)
			path := "/dav/projects/36/uid-caldav-test.ics"
			current := caldavGET(t, e, path)
			require.Equal(t, 200, current.Code)
			tag := current.Header().Get("ETag")
			header := http.Header{"If-Match": []string{`"unrelated,opaque"`}, "iF-mAtCh": []string{`W/` + tag, tag}}
			body := ""
			if method == http.MethodPut {
				body = NewVTodo("uid-caldav-test", "repeated fields").Build()
			}
			original := header.Clone()
			rec := strongRequest(t, e, method, path, body, header)
			want := 201
			if method == http.MethodDelete {
				want = 204
			}
			require.Equal(t, want, rec.Code, rec.Body.String())
			assert.Equal(t, original, header)
		})
	}
}

func TestPostmergeTaskReadsConcealProject(t *testing.T) {
	e := setupTestEnv(t)
	for _, method := range []string{http.MethodGet, http.MethodHead, "PROPFIND", "REPORT"} {
		t.Run(method, func(t *testing.T) {
			headers := map[string]string{"Authorization": basicAuthHeader("user1", fixturePassword)}
			missing := caldavRequest(t, e, method, "/dav/projects/999999/missing.ics", "", headers)
			concealed := caldavRequest(t, e, method, "/dav/projects/36/missing.ics", "", headers)
			require.Equal(t, http.StatusNotFound, missing.Code)
			assert.Equal(t, missing.Code, concealed.Code)
			assert.Equal(t, missing.Header().Get("Content-Type"), concealed.Header().Get("Content-Type"))
			assert.Equal(t, missing.Body.String(), concealed.Body.String())
		})
	}
}

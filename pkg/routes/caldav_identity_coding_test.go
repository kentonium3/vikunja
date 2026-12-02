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

package routes

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/files"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/keyvalue"
	"code.vikunja.io/api/pkg/user"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCalDAVIdentityCoding(t *testing.T) {
	config.InitDefaultConfig()
	log.InitLogger()
	files.InitTests()
	user.InitTests()
	models.SetupTests()
	events.Fake()
	keyvalue.InitStorage()
	db.LoadAndAssertFixtures(t)
	e := NewEcho()
	RegisterRoutes(e)
	// This response proves the real middleware still compresses unrelated routes.
	e.GET("/gzip-control", func(c *echo.Context) error { return c.String(200, strings.Repeat("control", 300)) })
	request := func(method, path, body, encoding string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("user15", "12345678")
		req.Header.Set("Accept-Encoding", encoding)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	path := "/dav/projects/36/identity-test.ics"
	body := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VTODO\r\nUID:identity-test\r\nSUMMARY:identity test\r\nDESCRIPTION:" + strings.Repeat("large resource ", 100) + "\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"
	require.Equal(t, 201, request(http.MethodPut, path, body, "identity").Code)
	get := request(http.MethodGet, path, "", "identity")
	require.Equal(t, 200, get.Code)
	require.Greater(t, get.Body.Len(), 256)
	for _, encoding := range []string{"identity", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			raw := request(http.MethodGet, path, "", encoding)
			require.Equal(t, 200, raw.Code)
			assert.Empty(t, raw.Header().Get("Content-Encoding"))
			assert.Equal(t, get.Body.String(), raw.Body.String())
			assert.Equal(t, fmt.Sprintf(`"caldav-v1-%x"`, sha256.Sum256(raw.Body.Bytes())), raw.Header().Get("ETag"))
			head := request(http.MethodHead, path, "", encoding)
			assert.Equal(t, 200, head.Code)
			assert.Empty(t, head.Body.String())
			assert.Empty(t, head.Header().Get("Content-Encoding"))
			assert.Equal(t, raw.Header().Get("ETag"), head.Header().Get("ETag"))
			assert.Equal(t, strconv.Itoa(raw.Body.Len()), head.Header().Get("Content-Length"))
		})
	}
	assert.Equal(t, "gzip", request(http.MethodGet, "/gzip-control", "", "gzip").Header().Get("Content-Encoding"))
}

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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOriginalResourceConditions(t *testing.T) {
	for _, test := range []struct {
		name   string
		header http.Header
		want   error
	}{
		{"absent", http.Header{}, nil},
		{"32 trailing empty members", http.Header{"If-Match": []string{`"current"` + strings.Repeat(",", 32)}}, nil},
		{"33 trailing empty members", http.Header{"If-Match": []string{`"current"` + strings.Repeat(",", 33)}}, ErrInvalidCalDAVCondition},
		{"repeated", http.Header{"If-Match": []string{`"other,tag"`}, "iF-mAtCh": []string{`W/"current", "current"`}}, nil},
		{"all empty", http.Header{"If-Match": []string{", ,"}}, ErrInvalidCalDAVCondition},
		{"weak only", http.Header{"If-Match": []string{`W/"current"`}}, ErrFalseCalDAVCondition},
		{"mixed wildcard", http.Header{"If-Match": []string{`*, "current"`}}, ErrInvalidCalDAVCondition},
		{"empty limit", http.Header{"If-Match": []string{",,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,,\"current\""}}, ErrInvalidCalDAVCondition},
	} {
		t.Run(test.name, func(t *testing.T) {
			condition := parseResourceCondition(test.header)
			err := condition.check(`"current"`, true)
			if test.want == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, test.want)
			}
			req := httptest.NewRequest(http.MethodPut, "/", nil)
			req.Header = test.header.Clone()
			req.Header.Set("If-None-Match", "other")
			before := req.Header.Clone()
			forwarded := conditionalRequest(req, condition)
			assert.Equal(t, before, req.Header)
			assert.Equal(t, "other", forwarded.Header.Get("If-None-Match"))
			if condition.present {
				assert.Equal(t, "*", forwarded.Header.Get("If-Match"))
			}
		})
	}
}

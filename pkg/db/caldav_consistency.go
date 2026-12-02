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

package db

import (
	"context"
	"fmt"

	"xorm.io/xorm"
)

// NewCalDAVSession preserves configured isolation and makes acquisition failures
// request errors. Ordinary CalDAV reads do not reserve a database writer.
func NewCalDAVSession(ctx context.Context) (*xorm.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := x.NewSession()
	attachSessionCache(s)
	SetSessionContext(ctx, s)
	if err := s.Begin(); err != nil {
		s.Close()
		return nil, fmt.Errorf("begin CalDAV transaction: %w", err)
	}
	return s, nil
}

// InvalidateSessionCache prevents discovery/permission memos from hiding rows
// committed before the authoritative comparison. Other sessions are untouched.
func InvalidateSessionCache(s *xorm.Session) {
	if c, ok := cacheForSession(s); ok {
		c.markDirty()
	}
}

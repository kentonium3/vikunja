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
	"testing"

	"code.vikunja.io/api/pkg/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCalDAVConsistencyCanceledAcquisition(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, err := NewCalDAVSession(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, s)
}

func TestCalDAVConsistencyScopedCacheInvalidation(t *testing.T) {
	config.InitDefaultConfig()
	engine, err := CreateTestEngine()
	require.NoError(t, err)
	first := engine.NewSession()
	defer first.Close()
	second := engine.NewSession()
	defer second.Close()
	attachSessionCache(first)
	attachSessionCache(second)
	cache1, _ := cacheForSession(first)
	cache2, _ := cacheForSession(second)
	cache1.set("permission", "old")
	cache2.set("permission", "other actor")
	InvalidateSessionCache(first)
	_, found := cache1.get("permission")
	assert.False(t, found)
	other, found := cache2.get("permission")
	assert.True(t, found)
	assert.Equal(t, "other actor", other)
	cache1.set("permission", "must not memoize again")
	_, found = cache1.get("permission")
	assert.False(t, found)
}

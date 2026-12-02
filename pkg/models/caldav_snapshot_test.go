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
	"context"
	"fmt"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
)

// Configured isolation does not promise a database snapshot across hydration
// queries. Only mutation comparisons require a fresh protected re-read.
func TestCalDAVSnapshotFreshAuthoritativeTask(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	first := true
	err := RunCalDAVMutation(context.Background(), &user.User{ID: 1}, func(s *xorm.Session) (CalDAVLockSet, error) {
		task, err := GetTaskByIDSimple(s, 2)
		if err != nil {
			return CalDAVLockSet{}, err
		}
		if first {
			first = false
			winner := db.NewSession()
			defer winner.Close()
			_, err = winner.ID(2).Cols("title").Update(&Task{Title: "fresh persisted title"})
			if err != nil {
				return CalDAVLockSet{}, err
			}
			if err = winner.Commit(); err != nil {
				return CalDAVLockSet{}, err
			}
		}
		return CalDAVLockSet{CandidateID: task.ID}, nil
	}, func(s *xorm.Session) error {
		task, err := GetTaskByIDSimple(s, 2)
		if err == nil {
			assert.Equal(t, "fresh persisted title", task.Title)
		}
		return err
	})
	require.NoError(t, err)
}

func TestCalDAVConsistencyReadOnlyRelationPartner(t *testing.T) {
	for _, projectID := range []int64{
		3,
		2,
	} {
		t.Run(fmt.Sprint(projectID), func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			setup := db.NewSession()
			partner := &Task{
				Title:       "partner",
				ProjectID:   projectID,
				CreatedByID: 3,
			}
			_, err := setup.Insert(partner)
			require.NoError(t, err)
			require.NoError(t, setup.Commit())
			require.NoError(t, setup.Close())
			called := false
			err = RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(2, partner.ID), func(s *xorm.Session) error {
				called = true
				relation := &TaskRelation{
					TaskID:       2,
					OtherTaskID:  partner.ID,
					RelationKind: RelationKindRelated,
				}
				return relation.Create(s, &user.User{ID: 1})
			})
			if projectID == 3 {
				require.NoError(t, err)
				assert.True(t, called)
			} else {
				require.Error(t, err)
				assert.False(t, called)
			}
		})
	}
}

func TestCalDAVConsistencyDiscoversRetainedAndRemovedPartners(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	s := db.NewSession()
	defer s.Close()
	_, err := s.ID(1).Cols("uid").Update(&Task{UID: "retained-parent"})
	require.NoError(t, err)
	relation := &TaskRelation{
		TaskID:       2,
		OtherTaskID:  1,
		RelationKind: RelationKindParenttask,
	}
	require.NoError(t, relation.Create(s, actor))
	retained, err := DiscoverCalDAVTaskLocks(s, actor, 2, RelatedTaskMap{
		RelationKindParenttask: []*Task{{UID: "retained-parent"}},
	})
	require.NoError(t, err)
	assert.Contains(t, retained.TaskIDs, int64(1))
	removed, err := DiscoverCalDAVTaskLocks(s, actor, 2, nil)
	require.NoError(t, err)
	assert.Contains(t, removed.TaskIDs, int64(1))
	implicitChild, err := DiscoverCalDAVTaskLocks(s, actor, 1, nil)
	require.NoError(t, err)
	assert.NotContains(t, implicitChild.TaskIDs, int64(2))
	assert.NotContains(t, implicitChild.TaskIDs, int64(29))
	explicitChild, err := DiscoverCalDAVTaskLocks(s, actor, 1, RelatedTaskMap{RelationKindSubtask: []*Task{}})
	require.NoError(t, err)
	assert.Contains(t, explicitChild.TaskIDs, int64(2))
	assert.Contains(t, explicitChild.TaskIDs, int64(29))
	events.CleanupPending(s)
}

func TestCalDAVConsistencyReservationPreservesTask(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	beforeSession := db.NewReadSession()
	before, err := GetTaskSimple(beforeSession, &Task{ID: 2})
	require.NoError(t, err)
	require.NoError(t, beforeSession.Close())
	require.NoError(t, RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(2), func(*xorm.Session) error { return nil }))
	afterSession := db.NewReadSession()
	defer afterSession.Close()
	after, err := GetTaskSimple(afterSession, &Task{ID: 2})
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

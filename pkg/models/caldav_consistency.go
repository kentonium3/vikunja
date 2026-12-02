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
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/web"

	"xorm.io/xorm"
	"xorm.io/xorm/schemas"
)

var (
	ErrCalDAVLockSetChanged       = errors.New("CalDAV selection changed while acquiring protection")
	ErrCalDAVReselectionExhausted = errors.New("CalDAV selection changed on all three attempts")
)

// CalDAVLockSet describes advisory identity, not a cached representation. TaskIDs
// must include every existing endpoint persistence can touch, including retained
// submitted relations. ProjectIDs also includes the destination for creation.
// Selection may fingerprint UID/edge resolution whose identity is not captured
// by these IDs. It must not contain rendered bytes or an ETag.
type CalDAVLockSet struct {
	CandidateID int64
	TaskIDs     []int64
	ProjectIDs  []int64
	Selection   string
}

type caldavProtection struct {
	CalDAVLockSet
	taskProjects map[int64]int64
	viewIDs      []int64
}

type CalDAVDiscovery func(*xorm.Session) (CalDAVLockSet, error)
type CalDAVMutation func(*xorm.Session) error

// DiscoverCalDAVTaskLocks includes retained submitted UID partners as well as
// removable parent/child edges. UID duplicates are all protected; the route's
// deterministic resolver still chooses which accessible partner to persist.
// A creation caller must append its destination project to ProjectIDs.
func DiscoverCalDAVTaskLocks(s *xorm.Session, a web.Auth, candidateID int64, submitted RelatedTaskMap) (CalDAVLockSet, error) {
	selected := CalDAVLockSet{CandidateID: candidateID}
	if candidateID != 0 {
		// Preserve the candidate's own authorization/trash errors even when
		// every relation partner is omitted by normal live-task hydration.
		can, err := (&Task{ID: candidateID}).CanUpdate(s, a)
		if err != nil {
			return CalDAVLockSet{}, err
		}
		if !can {
			return CalDAVLockSet{}, ErrGenericForbidden{}
		}
	}
	uids := []string{}
	for _, tasks := range submitted {
		for _, task := range tasks {
			uids = append(uids, task.UID)
		}
	}
	slices.Sort(uids)
	uids = slices.Compact(uids)
	identities := []string{}
	if len(uids) > 0 {
		partners, err := GetTasksByUIDs(s, uids, a)
		if err != nil {
			return CalDAVLockSet{}, err
		}
		for _, partner := range partners {
			selected.TaskIDs = append(selected.TaskIDs, partner.ID)
			identities = append(identities, fmt.Sprintf("uid:%q:%d", partner.UID, partner.ID))
		}
	}
	if candidateID != 0 {
		edges := []*TaskRelation{}
		if err := s.Where("task_id = ?", candidateID).Find(&edges); err != nil {
			return CalDAVLockSet{}, err
		}
		for _, edge := range edges {
			if edge.RelationKind != RelationKindParenttask && edge.RelationKind != RelationKindSubtask {
				continue
			}
			if edge.RelationKind == RelationKindSubtask {
				if _, explicit := submitted[RelationKindSubtask]; !explicit {
					continue
				}
			}
			// Trash retains relation rows. Only live partners can appear in the
			// hydrated representation and therefore be removed by replacement.
			_, err := GetTaskSimple(s, &Task{ID: edge.OtherTaskID})
			if IsErrTaskDoesNotExist(err) {
				continue
			}
			if err != nil {
				return CalDAVLockSet{}, err
			}
			can, err := edge.CanDelete(s, a)
			if IsErrTaskDoesNotExist(err) {
				continue
			}
			if err != nil {
				return CalDAVLockSet{}, err
			}
			if !can {
				continue
			}
			selected.TaskIDs = append(selected.TaskIDs, edge.OtherTaskID)
			identities = append(identities, fmt.Sprintf("edge:%q:%d", edge.RelationKind, edge.OtherTaskID))
		}
	}
	slices.Sort(selected.TaskIDs)
	selected.TaskIDs = slices.Compact(selected.TaskIDs)
	slices.Sort(identities)
	selected.Selection = strings.Join(identities, "\n")
	return selected, nil
}

// RunCalDAVMutation owns the transaction and pending events. discover runs first
// in an advisory session, then again after protection in a fresh, unmemoized
// transaction. Both callbacks must use their supplied session; discover must not
// write. mutate must authorize, hydrate, compare the original condition, persist
// and hydrate the result before returning. It must not commit or deliver events.
// All CalDAV mutations, including unconditional ones, share this boundary.
func RunCalDAVMutation(ctx context.Context, a web.Auth, discover CalDAVDiscovery, mutate CalDAVMutation) error {
	return runCalDAVMutation(ctx, a, discover, mutate, db.NewReadSession, db.NewCalDAVSession)
}

func runCalDAVMutation(ctx context.Context, a web.Auth, discover CalDAVDiscovery, mutate CalDAVMutation, readSession func() *xorm.Session, mutationSession func(context.Context) (*xorm.Session, error)) error {
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		advisory := readSession()
		db.SetSessionContext(ctx, advisory)
		db.InvalidateSessionCache(advisory)
		selected, err := discover(advisory)
		var protection caldavProtection
		if err == nil {
			protection, err = prepareCalDAVProtection(advisory, selected)
		}
		closeErr := advisory.Close()
		events.CleanupPending(advisory)
		if closeErr != nil {
			return fmt.Errorf("close CalDAV discovery: %w", closeErr)
		}
		if errors.Is(err, ErrCalDAVLockSetChanged) {
			continue
		}
		if err != nil {
			return err
		}

		s, err := mutationSession(ctx)
		if err != nil {
			return err
		}
		err = runCalDAVAttempt(s, a, protection, discover, mutate)
		if err != nil {
			rollbackErr := s.Rollback()
			closeErr = s.Close()
			events.CleanupPending(s)
			if rollbackErr != nil {
				return fmt.Errorf("rollback CalDAV mutation: %w", rollbackErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close CalDAV mutation: %w", closeErr)
			}
			if errors.Is(err, ErrCalDAVLockSetChanged) {
				continue
			}
			return err
		}
		if err = s.Commit(); err != nil {
			_ = s.Rollback()
			_ = s.Close()
			events.CleanupPending(s)
			return fmt.Errorf("commit CalDAV mutation: %w", err)
		}
		if err = s.Close(); err != nil {
			events.CleanupPending(s)
			return fmt.Errorf("release CalDAV mutation: %w", err)
		}
		events.DispatchPending(ctx, s)
		return nil
	}
	return ErrCalDAVReselectionExhausted
}

func prepareCalDAVProtection(s *xorm.Session, selected CalDAVLockSet) (caldavProtection, error) {
	selected.TaskIDs = slices.Clone(selected.TaskIDs)
	if selected.CandidateID != 0 {
		selected.TaskIDs = append(selected.TaskIDs, selected.CandidateID)
	}
	slices.Sort(selected.TaskIDs)
	selected.TaskIDs = slices.Compact(selected.TaskIDs)
	selected.ProjectIDs = slices.Clone(selected.ProjectIDs)
	tasks, err := GetTasksSimpleByIDs(s, selected.TaskIDs)
	if err != nil {
		return caldavProtection{}, err
	}
	taskProjects := make(map[int64]int64, len(tasks))
	for _, task := range tasks {
		taskProjects[task.ID] = task.ProjectID
		selected.ProjectIDs = append(selected.ProjectIDs, task.ProjectID)
	}
	if len(taskProjects) != len(selected.TaskIDs) {
		return caldavProtection{}, ErrCalDAVLockSetChanged
	}
	slices.Sort(selected.ProjectIDs)
	selected.ProjectIDs = slices.Compact(selected.ProjectIDs)
	views := []*ProjectView{}
	for _, id := range selected.ProjectIDs {
		projectViews, err := getViewsForProject(s, id)
		if err != nil {
			return caldavProtection{}, err
		}
		views = append(views, projectViews...)
	}
	return caldavProtection{
		CalDAVLockSet: selected,
		taskProjects:  taskProjects,
		viewIDs:       viewLockOrder(views),
	}, nil
}

func runCalDAVAttempt(s *xorm.Session, a web.Auth, protection caldavProtection, discover CalDAVDiscovery, mutate CalDAVMutation) error {
	db.InvalidateSessionCache(s)
	if db.Type() == schemas.SQLITE {
		// An UPDATE, even with no matching row, obtains SQLite writer ownership
		// before any authoritative SELECT. NoAutoTime keeps this reservation inert.
		_, err := s.Table(&Task{}).Where("id = ?", protection.CandidateID).
			NoAutoTime().Update(map[string]interface{}{"id": protection.CandidateID})
		if err != nil {
			return fmt.Errorf("reserve CalDAV writer: %w", err)
		}
	}
	// Lock the advisory union directly. The ordinary project-view discovery in
	// lockProjectViewsForPositionUpdate would establish an InnoDB snapshot
	// before a waiting writer commits. Do not perform ANY ordinary reads until
	// every view and task lock has completed, including authorization reads.
	for _, id := range protection.viewIDs {
		view := &ProjectView{}
		exists, err := lockingSession(s).ID(id).Get(view)
		if err != nil {
			return err
		}
		if !exists {
			return ErrCalDAVLockSetChanged
		}
	}
	for _, id := range protection.TaskIDs {
		task, err := GetTaskSimple(lockingSession(s), &Task{ID: id})
		if IsErrTaskDoesNotExist(err) {
			return ErrCalDAVLockSetChanged
		}
		if err != nil {
			return err
		}
		if task.ProjectID != protection.taskProjects[id] {
			return ErrCalDAVLockSetChanged
		}
	}
	db.InvalidateSessionCache(s)
	for _, id := range protection.TaskIDs {
		if id == protection.CandidateID {
			if _, err := lockTaskForWrite(s, a, id); err != nil {
				return err
			}
		} else {
			task := &Task{ID: id}
			can, _, err := task.CanRead(s, a)
			if err != nil {
				return err
			}
			if !can {
				return ErrGenericForbidden{}
			}
		}
	}
	db.InvalidateSessionCache(s)
	selected, err := discover(s)
	if err != nil {
		return err
	}
	fresh, err := prepareCalDAVProtection(s, selected)
	if err != nil {
		return err
	}
	if fresh.CandidateID != protection.CandidateID || fresh.Selection != protection.Selection ||
		!slices.Equal(fresh.TaskIDs, protection.TaskIDs) || !slices.Equal(fresh.ProjectIDs, protection.ProjectIDs) ||
		!slices.Equal(fresh.viewIDs, protection.viewIDs) || !maps.Equal(fresh.taskProjects, protection.taskProjects) {
		return ErrCalDAVLockSetChanged
	}
	return mutate(s)
}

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
	"context"
	"slices"

	caldavpkg "code.vikunja.io/api/pkg/caldav"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"github.com/samedi/caldav-go/data"
	"github.com/samedi/caldav-go/errs"
	"xorm.io/xorm"
)

// Refresh collection metadata and permissions in the supplied session. No
// transaction isolation or ordinary-read locking is introduced here.
func (vcls *VikunjaCaldavProjectStorage) refreshCollection(s *xorm.Session) error {
	if vcls.project == nil {
		return errs.ResourceNotFoundError
	}
	id := vcls.project.ID
	var p *models.Project
	var err error
	switch {
	case id == models.FavoritesPseudoProjectID:
		favorites := models.FavoritesPseudoProject
		p = &favorites
	case models.IsPseudoProjectID(id):
		sf, e := models.GetSavedFilterSimpleByID(s, models.GetSavedFilterIDFromProjectID(id))
		if models.IsErrSavedFilterDoesNotExist(e) {
			return errs.ResourceNotFoundError
		}
		if e != nil {
			return e
		}
		p = sf.ToProject()
	default:
		p, err = models.GetProjectSimpleByID(s, id)
	}
	if err != nil {
		return err
	}
	vcls.project = &models.ProjectWithTasksAndBuckets{Project: *p}
	can, err := vcls.canReadCollection(s)
	if err != nil {
		return err
	}
	if !can {
		return errs.ResourceNotFoundError
	}
	return nil
}

func (vcls *VikunjaCaldavProjectStorage) putResource(rpath, content string, create bool) (*data.Resource, error) {
	parsed, _, err := caldavpkg.ParseTaskFromVTODO(content)
	if err != nil {
		return nil, errs.ForbiddenError
	}
	uid := parsed.UID
	// Task URLs retain the addressed UID selection even if a submitted body uses
	// another UID. Collection PUT selects the validated submitted UID.
	if vcls.task != nil && vcls.task.UID != "" {
		uid = vcls.task.UID
	}
	preliminaryID := int64(0)
	if vcls.task != nil {
		preliminaryID = vcls.task.ID
	}
	var result *VikunjaProjectResourceAdapter
	err = models.RunCalDAVMutation(vcls.mutationContext(), vcls.user, func(s *xorm.Session) (models.CalDAVLockSet, error) {
		return vcls.discoverMutation(s, uid, parsed.RelatedTasks)
	}, func(s *xorm.Session) error {
		stored, err := vcls.resolveTask(s, uid)
		if err != nil {
			return err
		}
		// A task that left a pseudo collection is absent at this href. There
		// is no pseudo-project create permission to check for a conditional update.
		if stored == nil && vcls.condition.present && models.IsPseudoProjectID(vcls.project.ID) {
			return vcls.condition.check("", false)
		}
		if err := vcls.validatePutTarget(s, stored, uid, create, preliminaryID); err != nil {
			return err
		}

		vTask, props, err := caldavpkg.ParseTaskFromVTODO(content)
		if err != nil {
			return errs.ForbiddenError
		}
		vTask.ProjectID = vcls.project.ID
		if stored != nil {
			vTask.ID = stored.ID
			if models.IsPseudoProjectID(vcls.project.ID) {
				vTask.ProjectID = stored.ProjectID
			}
			can, err := denyArchived(vTask.CanUpdate(s, vcls.user))
			if err != nil {
				return err
			}
			if !can {
				return errs.ForbiddenError
			}
		} else {
			can, err := denyArchived(vTask.CanCreate(s, vcls.user))
			if err != nil {
				return err
			}
			if !can {
				return errs.ForbiddenError
			}
		}
		if err := vcls.checkMutationCondition(stored); err != nil {
			return err
		}
		var written *models.Task
		if stored != nil {
			written, err = vcls.updateTask(s, stored, vTask, props)
		} else {
			written, err = vcls.createTask(s, vTask)
		}
		if err != nil {
			return err
		}
		result, err = vcls.persistedResource(s, written.ID)
		return err
	})
	if err != nil {
		return nil, caldavMutationError(err)
	}
	r := data.NewResource(rpath, result)
	return &r, nil
}

// validatePutTarget preserves collection authorization and create/update precedence.
func (vcls *VikunjaCaldavProjectStorage) validatePutTarget(s *xorm.Session, stored *models.Task, uid string, create bool, preliminaryID int64) error {
	if !models.IsPseudoProjectID(vcls.project.ID) || stored != nil {
		if err := vcls.checkCollectionWrite(s, stored); err != nil {
			return err
		}
	}
	if create && stored != nil {
		return errs.ResourceNotFoundError
	}
	if !create && !vcls.condition.present && (stored == nil || (preliminaryID != 0 && stored.ID != preliminaryID)) {
		return errs.ResourceNotFoundError
	}
	if create && stored == nil && models.IsPseudoProjectID(vcls.project.ID) {
		existing, e := models.GetTasksByUIDs(s, []string{uid}, vcls.user)
		if e != nil {
			return e
		}
		for _, task := range existing {
			if task.UID == uid {
				return errs.ResourceNotFoundError
			}
		}
		return errs.ForbiddenError
	}

	return nil
}

func (vcls *VikunjaCaldavProjectStorage) createTask(s *xorm.Session, task *models.Task) (*models.Task, error) {
	// Preserve stale-href protection for unconditional creates.
	existing, e := models.GetTasksByUIDs(s, []string{task.UID}, vcls.user)
	if e != nil {
		return nil, e
	}
	for _, candidate := range existing {
		if candidate.UID == task.UID {
			return nil, errs.ResourceNotFoundError
		}
	}
	if err := applyDescriptionFromMarkdown(s, vcls.user, task, ""); err != nil {
		return nil, caldavTaskWriteError(err)
	}
	if err := task.Create(s, vcls.user); err != nil {
		return nil, caldavTaskWriteError(err)
	}
	labels := task.Labels
	task.Labels = nil
	if err := persistLabels(s, vcls.user, task, labels); err != nil {
		return nil, err
	}
	if err := persistRelations(s, vcls.user, task, task.RelatedTasks); err != nil {
		return nil, err
	}
	return task, nil
}

func (vcls *VikunjaCaldavProjectStorage) DeleteResource(_ string) error {
	uid := vcls.task.UID
	err := models.RunCalDAVMutation(vcls.mutationContext(), vcls.user, func(s *xorm.Session) (models.CalDAVLockSet, error) { return vcls.discoverMutation(s, uid, nil) }, func(s *xorm.Session) error {
		task, err := vcls.resolveTask(s, uid)
		if err != nil {
			return err
		}
		if task == nil && vcls.condition.present && models.IsPseudoProjectID(vcls.project.ID) {
			return vcls.condition.check("", false)
		}
		if err := vcls.checkCollectionWrite(s, task); err != nil {
			return err
		}
		if task != nil {
			can, e := denyArchived(task.CanDelete(s, vcls.user))
			if e != nil {
				return e
			}
			if !can {
				return errs.ForbiddenError
			}
		}
		if err := vcls.checkMutationCondition(task); err != nil {
			return err
		}
		if task == nil {
			return errs.ResourceNotFoundError
		}
		return task.Delete(s, vcls.user)
	})
	return caldavMutationError(err)
}

func (vcls *VikunjaCaldavProjectStorage) resolveTask(s *xorm.Session, uid string) (*models.Task, error) {
	if err := vcls.refreshCollection(s); err != nil {
		return nil, err
	}
	tasks, err := models.GetTasksByUIDs(s, []string{uid}, vcls.user)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(tasks, func(a, b *models.Task) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	ids := []int64{}
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	var members map[int64]bool
	if models.IsPseudoProjectID(vcls.project.ID) {
		members, err = vcls.collectionContainsAll(s, ids)
		if err != nil {
			return nil, err
		}
	}
	for _, t := range tasks {
		if t.UID != uid {
			continue
		}
		if t.ProjectID == vcls.project.ID || members[t.ID] {
			return t, nil
		}
	}
	return nil, nil
}

func (vcls *VikunjaCaldavProjectStorage) mutationContext() context.Context {
	if vcls.requestContext != nil {
		return vcls.requestContext
	}
	return context.Background()
}

func (vcls *VikunjaCaldavProjectStorage) discoverMutation(s *xorm.Session, uid string, submitted models.RelatedTaskMap) (models.CalDAVLockSet, error) {
	task, err := vcls.resolveTask(s, uid)
	if err != nil {
		return models.CalDAVLockSet{}, err
	}
	id := int64(0)
	if task != nil {
		id = task.ID
	}
	locks, err := models.DiscoverCalDAVTaskLocks(s, vcls.user, id, submitted)
	if err != nil {
		if models.IsErrProjectIsArchived(err) || models.IsErrGenericForbidden(err) {
			return locks, errs.ForbiddenError
		}
		return locks, err
	}
	if !models.IsPseudoProjectID(vcls.project.ID) {
		locks.ProjectIDs = append(locks.ProjectIDs, vcls.project.ID)
	}
	return locks, nil
}

func (vcls *VikunjaCaldavProjectStorage) checkMutationCondition(task *models.Task) error {
	tag := ""
	if task != nil {
		rr := VikunjaProjectResourceAdapter{
			project: vcls.project,
			task:    task,
		}
		tag = rr.CalculateEtag()
	}
	return vcls.condition.check(tag, task != nil)
}

func (vcls *VikunjaCaldavProjectStorage) persistedResource(s *xorm.Session, id int64) (*VikunjaProjectResourceAdapter, error) {
	db.InvalidateSessionCache(s)
	task := &models.Task{ID: id}
	if err := task.ReadOne(s, vcls.user); err != nil {
		return nil, err
	}
	if err := vcls.refreshCollection(s); err != nil {
		return nil, err
	}
	rr := &VikunjaProjectResourceAdapter{
		project: vcls.project,
		task:    task,
	}
	rr.GetContent()
	vcls.task = task
	return rr, nil
}

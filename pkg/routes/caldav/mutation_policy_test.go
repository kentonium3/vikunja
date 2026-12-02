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
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/user"

	"github.com/labstack/echo/v5"
	"github.com/samedi/caldav-go/errs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
	"xorm.io/xorm/contexts"
	"xorm.io/xorm/schemas"
)

func TestMutationPolicyHeaderVariants(t *testing.T) {
	for _, method := range []string{
		http.MethodPut,
		http.MethodGet,
		http.MethodDelete,
	} {
		for _, status := range []int{
			http.StatusCreated,
			http.StatusNoContent,
			http.StatusBadRequest,
			http.StatusPreconditionFailed,
		} {
			t.Run(fmt.Sprintf("%s/%d", method, status), func(t *testing.T) {
				h := http.Header{
					"ETag":     []string{"canonical"},
					"etag":     []string{"lowercase"},
					"eTaG":     []string{"mixed"},
					"Location": []string{"/kept"},
				}
				omitSuccessfulPUTETag(method, status, h)
				want := method != http.MethodPut || status < 200 || status >= 300
				for _, key := range []string{
					"ETag",
					"etag",
					"eTaG",
				} {
					_, found := h[key]
					assert.Equal(t, want, found)
				}
				assert.Equal(t, "/kept", h.Get("Location"))
			})
		}
	}
}

func TestMutationPolicyErrorClasses(t *testing.T) {
	infra := errors.New("deadlock")
	assert.Same(t, infra, caldavMutationError(infra))
	require.NoError(t, caldavMutationError(nil))
	require.ErrorIs(t, caldavMutationError(fmt.Errorf("wrapped: %w", models.ErrGenericForbidden{})), errs.ForbiddenError)
	require.ErrorIs(t, caldavMutationError(fmt.Errorf("wrapped: %w", models.ErrProjectIsArchived{ProjectID: 36})), errs.ForbiddenError)
	assert.Equal(t, http.StatusBadRequest, caldavMutationErrorStatus(fmt.Errorf("wrapped: %w", ErrInvalidCalDAVCondition)))
	assert.Equal(t, http.StatusPreconditionFailed, caldavMutationErrorStatus(fmt.Errorf("wrapped: %w", ErrFalseCalDAVCondition)))
	assert.Zero(t, caldavMutationErrorStatus(context.Canceled))
	assert.Zero(t, caldavMutationErrorStatus(errors.New("deadlock")))
	assert.Zero(t, caldavMutationErrorStatus(nil))
}

func TestMutationPolicyFalseConditionLeavesNoEffects(t *testing.T) {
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
			uid := "wp04-stale-policy"
			path := projectPath(36) + uid + ".ics"
			handler := TaskHandler
			params := taskParams(36, uid)
			if collection {
				path = projectPath(36)
				handler = ProjectHandler
				params = projectParams(36)
			}
			created, err := callCaldavHandler(t, handler, caldavFilterUser, http.MethodPut, path, calendarWithTask(uid, ""), params)
			require.NoError(t, err)
			require.Equal(t, http.StatusCreated, created.Code)
			request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(strings.ReplaceAll(calendarWithTask(uid, ""), "Calendar body test", "rejected stale title")))
			request.Header.Set("If-Match", "\"stale-version\"")
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(request, rec)
			c.Set("userBasicAuth", caldavFilterUser)
			c.SetPathValues(params)
			err = handler(c)
			requireHTTPStatus(t, http.StatusPreconditionFailed, rec, err)
			s := db.NewSession()
			defer s.Close()
			stored, err := models.GetTaskSimpleByUUID(s, uid)
			require.NoError(t, err)
			assert.Equal(t, "Calendar body test", stored.Title)
		})
	}
}

// Use the exact rendered bytes as the condition; legacy adapter timestamp tags
// are replaced by WP05 and cannot distinguish two writes within one second.
func mutationPolicyRenderedTag(s *xorm.Session, actor *user.User) (string, error) {
	task := &models.Task{ID: 2}
	if err := task.ReadOne(s, actor); err != nil {
		return "", err
	}
	adapter := &VikunjaProjectResourceAdapter{task: task}
	return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(adapter.GetContent()))), nil
}

func TestMutationPolicyTrashedParentAllowsLiveChild(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	setup := db.NewSession()
	defer setup.Close()
	defer events.CleanupPending(setup)
	relation := &models.TaskRelation{TaskID: 2, OtherTaskID: 1, RelationKind: models.RelationKindParenttask}
	require.NoError(t, relation.Create(setup, actor))
	require.NoError(t, (&models.Task{ID: 1}).Delete(setup, actor))
	require.NoError(t, setup.Commit())
	require.NoError(t, setup.Close())
	read := db.NewReadSession()
	condition, err := mutationPolicyRenderedTag(read, actor)
	require.NoError(t, err)
	require.NoError(t, read.Close())
	err = models.RunCalDAVMutation(context.Background(), actor, func(s *xorm.Session) (models.CalDAVLockSet, error) {
		return models.DiscoverCalDAVTaskLocks(s, actor, 2, nil)
	}, func(s *xorm.Session) error {
		current, err := mutationPolicyRenderedTag(s, actor)
		if err != nil {
			return err
		}
		if current != condition {
			return ErrFalseCalDAVCondition
		}
		task, err := models.GetTaskSimple(s, &models.Task{ID: 2})
		if err != nil {
			return err
		}
		task.Title = "live child with trashed parent"
		return task.Update(s, actor)
	})
	require.NoError(t, err)
	db.AssertExists(t, "tasks", map[string]interface{}{"id": int64(2), "title": "live child with trashed parent"}, false)
	db.AssertExists(t, "task_relations", map[string]interface{}{"task_id": int64(2), "other_task_id": int64(1), "relation_kind": models.RelationKindParenttask}, false)
	db.AssertExists(t, "task_relations", map[string]interface{}{"task_id": int64(1), "other_task_id": int64(2), "relation_kind": models.RelationKindSubtask}, false)
}

type mutationPolicyWaitKey struct{}
type mutationPolicyWait struct {
	once    sync.Once
	reached chan struct{}
}
type mutationPolicyWaitHook struct{}

func (mutationPolicyWaitHook) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if wait, ok := c.Ctx.Value(mutationPolicyWaitKey{}).(*mutationPolicyWait); ok {
		query := strings.ToUpper(c.SQL)
		if strings.Contains(query, "FOR UPDATE") && strings.Contains(query, "PROJECT_VIEWS") {
			wait.once.Do(func() { close(wait.reached) })
		}
	}
	return c.Ctx, nil
}
func (mutationPolicyWaitHook) AfterProcess(c *contexts.ContextHook) error { return c.Err }

func TestMutationPolicyWaitingWriterUsesCurrentRenderedCondition(t *testing.T) {
	if db.Type() == schemas.SQLITE {
		t.Skip("server locking-read regression; independent SQLite WAL contention is covered by models")
	}
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	setup := db.NewSession()
	relation := &models.TaskRelation{TaskID: 2, OtherTaskID: 1, RelationKind: models.RelationKindParenttask}
	require.NoError(t, relation.Create(setup, actor))
	require.NoError(t, setup.Commit())
	events.CleanupPending(setup)
	require.NoError(t, setup.Close())
	read := db.NewReadSession()
	condition, err := mutationPolicyRenderedTag(read, actor)
	require.NoError(t, err)
	read.Engine().AddHook(mutationPolicyWaitHook{})
	require.NoError(t, read.Close())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	holder, err := db.NewCalDAVSession(ctx)
	require.NoError(t, err)
	defer holder.Close()
	defer events.CleanupPending(holder)
	views := []*models.ProjectView{}
	require.NoError(t, holder.Where("project_id = ?", 1).OrderBy("id").ForUpdate().Find(&views))
	require.NotEmpty(t, views)
	_, err = models.GetTaskSimple(holder.ForUpdate(), &models.Task{ID: 2})
	require.NoError(t, err)
	wait := &mutationPolicyWait{reached: make(chan struct{})}
	result := make(chan error, 1)
	done := make(chan struct{})
	callbacks := 0
	discover := func(s *xorm.Session) (models.CalDAVLockSet, error) {
		return models.DiscoverCalDAVTaskLocks(s, actor, 2, nil)
	}
	mutate := func(s *xorm.Session) error {
		current, err := mutationPolicyRenderedTag(s, actor)
		if err != nil {
			return err
		}
		if current != condition {
			return ErrFalseCalDAVCondition
		}
		events.OnCommit(s, func() error { callbacks++; return nil })
		_, err = s.ID(2).Cols("title").Update(&models.Task{Title: "conditional loser"})
		return err
	}
	go func() {
		defer close(done)
		result <- models.RunCalDAVMutation(context.WithValue(ctx, mutationPolicyWaitKey{}, wait), actor, discover, mutate)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("waiting writer failed to release")
		}
	}()
	select {
	case <-wait.reached:
	case err := <-result:
		t.Fatalf("contender escaped held view: %v", err)
	case <-ctx.Done():
		t.Fatal("contender never reached held view")
	}
	_, err = holder.ID(2).Cols("title").Update(&models.Task{Title: "committed byte-changing winner"})
	require.NoError(t, err)
	require.NoError(t, holder.Commit())
	require.NoError(t, holder.Close())
	select {
	case err = <-result:
	case <-ctx.Done():
		t.Fatal("contender failed to finish after winner commit")
	}
	require.ErrorIs(t, err, ErrFalseCalDAVCondition)
	assert.Equal(t, http.StatusPreconditionFailed, caldavMutationErrorStatus(err))
	assert.Zero(t, callbacks)
	db.AssertExists(t, "tasks", map[string]interface{}{"id": int64(2), "title": "committed byte-changing winner"}, false)
	for _, edge := range []map[string]interface{}{
		{"task_id": int64(2), "other_task_id": int64(1), "relation_kind": models.RelationKindParenttask},
		{"task_id": int64(1), "other_task_id": int64(2), "relation_kind": models.RelationKindSubtask},
	} {
		db.AssertExists(t, "task_relations", edge, false)
	}
	read = db.NewReadSession()
	condition, err = mutationPolicyRenderedTag(read, actor)
	require.NoError(t, err)
	require.NoError(t, read.Close())
	require.NoError(t, models.RunCalDAVMutation(ctx, actor, discover, mutate))
	assert.Equal(t, 1, callbacks)
	db.AssertExists(t, "tasks", map[string]interface{}{"id": int64(2), "title": "conditional loser"}, false)
	for _, edge := range []map[string]interface{}{
		{"task_id": int64(2), "other_task_id": int64(1), "relation_kind": models.RelationKindParenttask},
		{"task_id": int64(1), "other_task_id": int64(2), "relation_kind": models.RelationKindSubtask},
	} {
		db.AssertExists(t, "task_relations", edge, false)
	}
}

func TestMutationPolicyDiscoveryPreservesCandidateTrashError(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	setup := db.NewSession()
	defer setup.Close()
	defer events.CleanupPending(setup)
	require.NoError(t, (&models.TaskRelation{TaskID: 2, OtherTaskID: 1, RelationKind: models.RelationKindParenttask}).Create(setup, actor))
	// Both endpoints are trashed: skipping the invisible partner must never hide
	// the candidate authorization error returned by relation permission checks.
	require.NoError(t, (&models.Task{ID: 1}).Delete(setup, actor))
	require.NoError(t, (&models.Task{ID: 2}).Delete(setup, actor))
	require.NoError(t, setup.Commit())
	require.NoError(t, setup.Close())
	read := db.NewReadSession()
	defer read.Close()
	_, err := models.DiscoverCalDAVTaskLocks(read, actor, 2, nil)
	require.True(t, models.IsErrTaskIsInTrash(err), "candidate authorization error must survive: %v", err)
}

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
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/files"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
	"xorm.io/xorm"
	"xorm.io/xorm/contexts"
	"xorm.io/xorm/names"
	"xorm.io/xorm/schemas"
)

func caldavTestDiscovery(endpoints ...int64) func(*xorm.Session) (CalDAVLockSet, error) {
	return func(*xorm.Session) (CalDAVLockSet, error) {
		return CalDAVLockSet{
			CandidateID: 2,
			TaskIDs:     endpoints,
		}, nil
	}
}

func TestCalDAVConcurrencyRetainedRelation(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	setup := db.NewSession()
	rel := &TaskRelation{
		TaskID:       2,
		OtherTaskID:  1,
		RelationKind: RelationKindParenttask,
	}
	require.NoError(t, rel.Create(setup, actor))
	require.NoError(t, setup.Commit())
	require.NoError(t, setup.Close())
	events.CleanupPending(setup)

	// Independent committed writer wins after advisory discovery, before lock
	// acquisition. No private lock helper is paused to manufacture this ordering.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	advisoryDone := make(chan struct{})
	winnerDone := make(chan error, 1)
	go func() {
		<-advisoryDone
		s, err := db.NewCalDAVSession(ctx)
		if err != nil {
			winnerDone <- err
			return
		}
		defer s.Close()
		defer events.CleanupPending(s)
		winner := &Task{
			ID:    2,
			Title: "CalDAV winner",
		}
		err = winner.Update(s, actor)
		if err == nil {
			err = s.Commit()
		}
		winnerDone <- err
	}()
	stale := errors.New("stale representation")
	calls := 0
	err := RunCalDAVMutation(ctx, actor, func(*xorm.Session) (CalDAVLockSet, error) {
		calls++
		if calls == 1 {
			close(advisoryDone)
			select {
			case err := <-winnerDone:
				if err != nil {
					return CalDAVLockSet{}, err
				}
			case <-ctx.Done():
				return CalDAVLockSet{}, ctx.Err()
			}
		}
		return CalDAVLockSet{
			CandidateID: 2,
			TaskIDs:     []int64{1},
		}, nil
	}, func(s *xorm.Session) error {
		task, err := GetTaskByIDSimple(s, 2)
		if err != nil {
			return err
		}
		if task.Title == "CalDAV winner" {
			return stale
		}
		task.Title = "rejected loser"
		if err := task.Update(s, actor); err != nil {
			return err
		}
		retained := &TaskRelation{
			TaskID:       2,
			OtherTaskID:  1,
			RelationKind: RelationKindParenttask,
		}
		err = retained.Create(s, actor)
		if IsErrRelationAlreadyExists(err) {
			return nil
		}
		return err
	})
	require.ErrorIs(t, err, stale)
	db.AssertExists(t, "tasks", map[string]interface{}{
		"id":    int64(2),
		"title": "CalDAV winner",
	}, false)
	db.AssertCount(t, "task_relations", builder.Eq{
		"task_id":       int64(2),
		"other_task_id": int64(1),
	}, 1)

	// Same retained, lower-ID partner succeeds with a fresh representation.
	require.NoError(t, RunCalDAVMutation(ctx, actor, caldavTestDiscovery(1), func(s *xorm.Session) error {
		retained := &TaskRelation{
			TaskID:       2,
			OtherTaskID:  1,
			RelationKind: RelationKindParenttask,
		}
		err := retained.Create(s, actor)
		if IsErrRelationAlreadyExists(err) {
			return nil
		}
		return err
	}))
}

func TestCalDAVConcurrencyRetryExhaustionAndRollback(t *testing.T) {
	for _, change := range []string{
		"candidate",
		"endpoint",
		"project",
		"selection",
	} {
		t.Run(change, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			calls := 0
			err := RunCalDAVMutation(context.Background(), &user.User{ID: 1}, func(*xorm.Session) (CalDAVLockSet, error) {
				calls++
				set := CalDAVLockSet{
					CandidateID: 2,
					TaskIDs:     []int64{1},
				}
				if calls%2 == 0 {
					switch change {
					case "candidate":
						set.CandidateID = 1
					case "endpoint":
						set.TaskIDs = []int64{3}
					case "project":
						set.ProjectIDs = []int64{3}
					case "selection":
						set.Selection = "changed UID resolution"
					}
				}
				return set, nil
			}, func(*xorm.Session) error { t.Error("changed selection must not persist"); return nil })
			require.ErrorIs(t, err, ErrCalDAVReselectionExhausted)
			assert.Equal(t, 6, calls)
			require.NoError(t, RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(1), func(*xorm.Session) error { return nil }))
		})
	}
}

func TestCalDAVConcurrencyRollbackDropsRowsAndEvents(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	callbacks := 0
	rejected := errors.New("false condition")
	placeholder := &Task{
		Title:     "rejected placeholder",
		ProjectID: 1,
		UID:       "wp04-rejected-placeholder",
	}
	label := &Label{Title: "rejected category"}
	err := RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(1), func(s *xorm.Session) error {
		events.OnCommit(s, func() error { callbacks++; return nil })
		actor := &user.User{ID: 1}
		if err := placeholder.Create(s, actor); err != nil {
			return err
		}
		if err := label.Create(s, actor); err != nil {
			return err
		}
		if err := (&LabelTask{
			TaskID:  placeholder.ID,
			LabelID: label.ID,
		}).Create(s, actor); err != nil {
			return err
		}
		if err := (&TaskRelation{
			TaskID:       2,
			OtherTaskID:  placeholder.ID,
			RelationKind: RelationKindParenttask,
		}).Create(s, actor); err != nil {
			return err
		}
		_, err := s.ID(2).Cols("title").Update(&Task{Title: "rolled back"})
		if err != nil {
			return err
		}
		return rejected
	})
	require.ErrorIs(t, err, rejected)
	assert.Zero(t, callbacks)
	db.AssertMissing(t, "tasks", map[string]interface{}{"title": "rolled back"})
	db.AssertMissing(t, "tasks", map[string]interface{}{"uid": placeholder.UID})
	db.AssertMissing(t, "labels", map[string]interface{}{"title": label.Title})
	db.AssertMissing(t, "label_tasks", map[string]interface{}{"label_id": label.ID})
	db.AssertMissing(t, "task_positions", map[string]interface{}{"task_id": placeholder.ID})
	db.AssertMissing(t, "task_buckets", map[string]interface{}{"task_id": placeholder.ID})
	db.AssertMissing(t, "task_relations", map[string]interface{}{"other_task_id": placeholder.ID})
	require.NoError(t, RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(), func(s *xorm.Session) error {
		events.OnCommit(s, func() error { callbacks++; return nil })
		return nil
	}))
	assert.Equal(t, 1, callbacks)
}

// Query barriers observe database acquisition, never private helper call order.
type caldavAcquisitionKey struct{}
type caldavAcquisition struct {
	once    sync.Once
	reached chan struct{}
}
type caldavAcquisitionHook struct{}

type caldavQueryAuditKey struct{}
type caldavQueryAuditHook struct{}

func (caldavQueryAuditHook) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if queries, ok := c.Ctx.Value(caldavQueryAuditKey{}).(*[]string); ok {
		if sql := strings.ToUpper(c.SQL); strings.HasPrefix(sql, "SELECT") {
			*queries = append(*queries, sql)
		}
	}
	return c.Ctx, nil
}

func (caldavQueryAuditHook) AfterProcess(c *contexts.ContextHook) error { return c.Err }

func TestCalDAVConcurrencyReadsFollowCompleteProtection(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	actor := &user.User{ID: 1}
	setup := db.NewSession()
	require.NoError(t, (&TaskRelation{TaskID: 2, OtherTaskID: 1, RelationKind: RelationKindParenttask}).Create(setup, actor))
	require.NoError(t, setup.Commit())
	events.CleanupPending(setup)
	require.NoError(t, setup.Close())
	discover := func(s *xorm.Session) (CalDAVLockSet, error) {
		return DiscoverCalDAVTaskLocks(s, actor, 2, nil)
	}
	advisory := db.NewReadSession()
	selected, err := discover(advisory)
	require.NoError(t, err)
	require.Contains(t, selected.TaskIDs, int64(1))
	protection, err := prepareCalDAVProtection(advisory, selected)
	require.NoError(t, err)
	advisory.Engine().AddHook(caldavQueryAuditHook{})
	require.NoError(t, advisory.Close())
	queries := []string{}
	ctx := context.WithValue(context.Background(), caldavQueryAuditKey{}, &queries)
	s, err := db.NewCalDAVSession(ctx)
	require.NoError(t, err)
	defer s.Close()
	defer func() { assert.NoError(t, s.Rollback()) }()
	defer events.CleanupPending(s)
	require.NoError(t, runCalDAVAttempt(s, actor, protection, discover, func(*xorm.Session) error { return nil }))
	// Every known view and task must be protected before an authorization or
	// discovery read can establish InnoDB's consistent-read snapshot. SQLite
	// reserves its writer first, and retains the same logical row order.
	tables := make([]string, len(protection.viewIDs)+len(protection.TaskIDs))
	for i := range tables {
		tables[i] = "PROJECT_VIEWS"
		if i >= len(protection.viewIDs) {
			tables[i] = "TASKS"
		}
	}
	require.GreaterOrEqual(t, len(queries), len(tables))
	for i, table := range tables {
		assert.Contains(t, queries[i], table, "read before complete protection: %s", queries[i])
		if db.Type() != schemas.SQLITE {
			assert.Contains(t, queries[i], "FOR UPDATE", "ordinary read before complete protection")
		}
	}
}

func (caldavAcquisitionHook) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if barrier, ok := c.Ctx.Value(caldavAcquisitionKey{}).(*caldavAcquisition); ok {
		sql := strings.ToUpper(c.SQL)
		serverViewLock := strings.Contains(sql, "FOR UPDATE") && strings.Contains(sql, "PROJECT_VIEWS")
		sqliteReservation := db.Type() == schemas.SQLITE && strings.HasPrefix(sql, "UPDATE")
		if serverViewLock || sqliteReservation {
			barrier.once.Do(func() { close(barrier.reached) })
		}
	}
	return c.Ctx, nil
}
func (caldavAcquisitionHook) AfterProcess(c *contexts.ContextHook) error { return c.Err }

type caldavTestSessions struct {
	read        func() *xorm.Session
	transaction func(context.Context) (*xorm.Session, error)
}

func caldavConfiguredSessions() caldavTestSessions {
	return caldavTestSessions{
		read:        db.NewReadSession,
		transaction: db.NewCalDAVSession,
	}
}

// Clone the existing fixtures with xorm into file/WAL mode. Shared-cache memory
// SQLite reports SQLITE_LOCKED instead of waiting on a second table writer.
func caldavWALSessions(t *testing.T) caldavTestSessions {
	t.Helper()
	engine, err := xorm.NewEngine("sqlite3", filepath.Join(t.TempDir(), "caldav.db")+"?_journal_mode=WAL&_busy_timeout=5000")
	require.NoError(t, err)
	engine.SetMapper(names.GonicMapper{})
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	tables := append(GetTables(), user.GetTables()...)
	tables = append(tables, files.GetTables()...)
	require.NoError(t, engine.Sync2(tables...))
	source := db.NewReadSession()
	defer source.Close()
	for _, table := range tables {
		rows := reflect.New(reflect.SliceOf(reflect.TypeOf(table)))
		require.NoError(t, source.Unscoped().Find(rows.Interface()))
		if rows.Elem().Len() > 0 {
			insert := engine.NewSession()
			// Legacy fixture tokens have NULL hashes. Their Go string fields
			// read as empty strings, so retain NULL on the fixture copy.
			if _, ok := table.(*APIToken); ok {
				insert.Nullable("token_sha256", "token_hash")
			}
			_, err = insert.Insert(rows.Interface())
			closeErr := insert.Close()
			require.NoError(t, err)
			require.NoError(t, closeErr)
		}
	}
	return caldavTestSessions{
		read: engine.NewSession,
		transaction: func(ctx context.Context) (*xorm.Session, error) {
			s := engine.NewSession().Context(ctx)
			if err := s.Begin(); err != nil {
				s.Close()
				return nil, err
			}
			return s, nil
		},
	}
}

func TestCalDAVConcurrencyViewFirstContender(t *testing.T) {
	// Server engines use the configured fixture DB; SQLite uses its real file/WAL
	// waiting semantics in addition to the fixture rediscovery tests above.
	for _, operation := range []string{
		"put-put",
		"put-delete",
		"delete-delete",
		"delete-put",
		"retained",
		"add",
		"remove",
		"move-partner",
		"new-view",
	} {
		t.Run(operation, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			sessions := caldavConfiguredSessions()
			if db.Type() == schemas.SQLITE {
				sessions = caldavWALSessions(t)
			}
			actor := &user.User{ID: 1}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			setup, err := sessions.transaction(ctx)
			require.NoError(t, err)
			_, err = setup.ID(1).Cols("uid").Update(&Task{UID: "contention-parent"})
			require.NoError(t, err)
			if operation == "retained" || operation == "remove" {
				require.NoError(t, (&TaskRelation{
					TaskID:       2,
					OtherTaskID:  1,
					RelationKind: RelationKindParenttask,
				}).Create(setup, actor))
			}
			require.NoError(t, setup.Commit())
			events.CleanupPending(setup)
			require.NoError(t, setup.Close())

			holder, err := sessions.transaction(ctx)
			require.NoError(t, err)
			defer holder.Close()
			defer events.CleanupPending(holder)
			if db.Type() == schemas.SQLITE {
				_, err = holder.Table(&Task{}).Where("id = ?", 2).NoAutoTime().Update(map[string]interface{}{"id": int64(2)})
				require.NoError(t, err)
			}
			_, err = lockProjectViewsForPositionUpdate(holder, 1, 10)
			require.NoError(t, err)
			original, err := GetTaskSimple(holder, &Task{ID: 2})
			require.NoError(t, err)
			barrier := &caldavAcquisition{reached: make(chan struct{})}
			holder.Engine().AddHook(caldavAcquisitionHook{})
			contenderCtx := context.WithValue(ctx, caldavAcquisitionKey{}, barrier)
			stale := errors.New("false original condition")
			result := make(chan error, 1)
			callbacks := 0
			var submitted RelatedTaskMap
			if operation == "retained" || operation == "add" || operation == "move-partner" {
				submitted = RelatedTaskMap{RelationKindParenttask: []*Task{{UID: "contention-parent"}}}
			}
			discover := func(s *xorm.Session) (CalDAVLockSet, error) {
				task, err := GetTaskSimple(s, &Task{ID: 2})
				if IsErrTaskDoesNotExist(err) {
					return CalDAVLockSet{ProjectIDs: []int64{1}}, nil
				}
				if err != nil {
					return CalDAVLockSet{}, err
				}
				selected, err := DiscoverCalDAVTaskLocks(s, actor, task.ID, submitted)
				if err == nil && (operation == "retained" || operation == "add" || operation == "remove" || operation == "move-partner") {
					assert.Contains(t, selected.TaskIDs, int64(1), "production discovery must protect the lower-ID partner")
				}
				return selected, err
			}
			mutate := func(s *xorm.Session) error {
				task, err := GetTaskSimple(s, &Task{ID: 2})
				if IsErrTaskDoesNotExist(err) {
					return stale
				}
				if err != nil {
					return err
				}
				if task.Title != original.Title {
					return stale
				}
				events.OnCommit(s, func() error { callbacks++; return nil })
				if strings.HasSuffix(operation, "delete") {
					return task.Delete(s, actor)
				}
				task.Title = "rejected loser"
				if err := task.Update(s, actor); err != nil {
					return err
				}
				rel := &TaskRelation{
					TaskID:       2,
					OtherTaskID:  1,
					RelationKind: RelationKindParenttask,
				}
				if operation == "remove" {
					return rel.Delete(s, actor)
				}
				if operation == "retained" || operation == "add" {
					err = rel.Create(s, actor)
					if !IsErrRelationAlreadyExists(err) {
						return err
					}
				}
				return nil
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				result <- runCalDAVMutation(contenderCtx, actor, discover, mutate, sessions.read, sessions.transaction)
			}()
			defer func() {
				cancel()
				_ = holder.Rollback()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Error("contender failed to release after cancellation")
				}
			}()
			select {
			case <-barrier.reached:
			case err := <-result:
				t.Fatalf("contender escaped held protection: %v", err)
			case <-ctx.Done():
				t.Fatal("contender never attempted database acquisition")
			}
			// The existing model writer touches both the candidate and lower-ID partner
			// under its view-first boundary, and changes the candidates served bytes.
			_, _, err = lockViewsAndTasksForWrite(holder, actor, []int64{
				1,
				2,
			}, 10)
			require.NoError(t, err, "existing writer must finish without a task/view deadlock")
			if strings.HasPrefix(operation, "delete") {
				err = (&Task{ID: 2}).Delete(holder, actor)
			} else {
				err = (&Task{
					ID:    2,
					Title: "byte-changing winner",
				}).Update(holder, actor)
			}
			require.NoError(t, err)
			if operation == "move-partner" {
				require.NoError(t, (&Task{
					ID:        1,
					ProjectID: 10,
					Title:     "moved partner",
				}).Update(holder, actor))
			}
			if operation == "new-view" {
				_, err = holder.Insert(&ProjectView{
					ProjectID: 1,
					Title:     "new applicable view",
				})
				require.NoError(t, err)
			}
			require.NoError(t, holder.Commit())
			require.NoError(t, holder.Close())
			select {
			case err := <-result:
				require.ErrorIs(t, err, stale)
			case <-ctx.Done():
				t.Fatal("contender failed to finish after releasing protection")
			}
			assert.Zero(t, callbacks)
			verify := sessions.read()
			defer verify.Close()
			exists, err := verify.Where("title = ?", "rejected loser").Exist(&Task{})
			require.NoError(t, err)
			assert.False(t, exists)
			assertCalDAVReciprocalRelation(t, verify, operation == "retained" || operation == "remove")
			// Fresh-condition control exercises the actual redundant relation Create
			// path, plus add/remove persistence with the same complete endpoint set.
			if !strings.HasPrefix(operation, "delete") {
				original.Title = "byte-changing winner"
				require.NoError(t, runCalDAVMutation(ctx, actor, discover, mutate, sessions.read, sessions.transaction))
				assert.Equal(t, 1, callbacks)
				assertCalDAVReciprocalRelation(t, verify, operation == "retained" || operation == "add")
			}
		})
	}
}

func assertCalDAVReciprocalRelation(t *testing.T, s *xorm.Session, present bool) {
	t.Helper()
	for _, edge := range []*TaskRelation{
		{TaskID: 2, OtherTaskID: 1, RelationKind: RelationKindParenttask},
		{TaskID: 1, OtherTaskID: 2, RelationKind: RelationKindSubtask},
	} {
		exists, err := s.Exist(edge)
		require.NoError(t, err)
		assert.Equal(t, present, exists, "reciprocal edge %+v", edge)
	}
}

func TestCalDAVConsistencyCancellationAndCommitFailure(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	canceled, stop := context.WithCancel(context.Background())
	stop()
	called := false
	err := RunCalDAVMutation(canceled, &user.User{ID: 1}, func(*xorm.Session) (CalDAVLockSet, error) {
		called = true
		return CalDAVLockSet{}, nil
	}, func(*xorm.Session) error { called = true; return nil })
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, called)

	observer := db.NewReadSession()
	pool := observer.Engine().DB()
	require.NoError(t, observer.Close())
	// Cancellation can discard the transaction connection. Keep the shared-memory
	// SQLite fixture alive even if the pool had no other open connections.
	keeper, err := pool.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, keeper.Close()) })
	inUse := pool.Stats().InUse
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	callbacks := 0
	err = RunCalDAVMutation(ctx, &user.User{ID: 1}, caldavTestDiscovery(), func(s *xorm.Session) error {
		events.OnCommit(s, func() error { callbacks++; return nil })
		_, err := s.ID(2).Cols("title").Update(&Task{Title: "commit must fail"})
		if err != nil {
			return err
		}
		cancel()
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "commit CalDAV mutation")
	// database/sql may return the canceled Commit before its awaitDone goroutine
	// finishes rolling back. Wait for connection release before querying through
	// another connection, which otherwise races SQLite shared-cache table locks.
	require.Eventually(t, func() bool {
		return pool.Stats().InUse == inUse
	}, 5*time.Second, time.Millisecond, "canceled transaction must release its connection")
	assert.Zero(t, callbacks)
	db.AssertMissing(t, "tasks", map[string]interface{}{"title": "commit must fail"})
	require.NoError(t, RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(), func(*xorm.Session) error { return nil }))
}

func TestCalDAVConcurrencyRetryReleasesPendingEffects(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	callbacks := 0
	attempts := 0
	err := RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(1), func(s *xorm.Session) error {
		attempts++
		events.OnCommit(s, func() error { callbacks++; return nil })
		_, err := s.ID(2).Cols("title").Update(&Task{Title: "discarded attempt"})
		if err != nil {
			return err
		}
		return ErrCalDAVLockSetChanged
	})
	require.ErrorIs(t, err, ErrCalDAVReselectionExhausted)
	assert.Equal(t, 3, attempts)
	assert.Zero(t, callbacks)
	db.AssertMissing(t, "tasks", map[string]interface{}{"title": "discarded attempt"})
	require.NoError(t, RunCalDAVMutation(context.Background(), &user.User{ID: 1}, caldavTestDiscovery(1), func(*xorm.Session) error { return nil }))
}

func TestCalDAVConcurrencyReselectsCandidate(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	calls := 0
	err := RunCalDAVMutation(context.Background(), &user.User{ID: 1}, func(*xorm.Session) (CalDAVLockSet, error) {
		calls++
		id := int64(3)
		if calls == 1 {
			id = 2
		}
		return CalDAVLockSet{CandidateID: id}, nil
	}, func(s *xorm.Session) error {
		_, err := s.ID(3).Cols("title").Update(&Task{Title: "reselected winner"})
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, 4, calls)
	db.AssertExists(t, "tasks", map[string]interface{}{
		"id":    int64(2),
		"title": "task #2 done",
	}, false)
	db.AssertExists(t, "tasks", map[string]interface{}{
		"id":    int64(3),
		"title": "reselected winner",
	}, false)
}

func TestCalDAVConcurrencyUnconditionalCalDAVCompetitor(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	sessions := caldavConfiguredSessions()
	if db.Type() == schemas.SQLITE {
		sessions = caldavWALSessions(t)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	actor := &user.User{ID: 1}
	held := make(chan struct{})
	release := make(chan struct{})
	winnerResult := make(chan error, 1)
	loserResult := make(chan error, 1)
	stale := errors.New("stale after unconditional CalDAV")
	read := sessions.read()
	original, err := GetTaskSimple(read, &Task{ID: 2})
	require.NoError(t, err)
	read.Engine().AddHook(caldavAcquisitionHook{})
	require.NoError(t, read.Close())
	go func() {
		winnerResult <- runCalDAVMutation(ctx, actor, caldavTestDiscovery(), func(s *xorm.Session) error {
			_, err := s.ID(2).Cols("title").Update(&Task{Title: "unconditional winner"})
			if err != nil {
				return err
			}
			close(held)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}, sessions.read, sessions.transaction)
	}()
	select {
	case <-held:
	case err := <-winnerResult:
		t.Fatalf("winner failed before acquisition: %v", err)
	case <-ctx.Done():
		t.Fatal("winner did not acquire")
	}
	barrier := &caldavAcquisition{reached: make(chan struct{})}
	go func() {
		loserResult <- runCalDAVMutation(context.WithValue(ctx, caldavAcquisitionKey{}, barrier), actor, caldavTestDiscovery(), func(s *xorm.Session) error {
			task, err := GetTaskSimple(s, &Task{ID: 2})
			if err != nil {
				return err
			}
			if task.Title != original.Title {
				return stale
			}
			_, err = s.ID(2).Cols("title").Update(&Task{Title: "must not persist"})
			return err
		}, sessions.read, sessions.transaction)
	}()
	select {
	case <-barrier.reached:
	case err := <-loserResult:
		t.Fatalf("loser escaped boundary: %v", err)
	case <-ctx.Done():
		t.Fatal("loser did not acquire")
	}
	close(release)
	select {
	case err := <-winnerResult:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("winner did not commit")
	}
	select {
	case err := <-loserResult:
		require.ErrorIs(t, err, stale)
	case <-ctx.Done():
		t.Fatal("loser did not finish")
	}
	verify := sessions.read()
	defer verify.Close()
	task, err := GetTaskSimple(verify, &Task{ID: 2})
	require.NoError(t, err)
	assert.Equal(t, "unconditional winner", task.Title)
}

func TestCalDAVConcurrencyRetainedSetExhaustion(t *testing.T) {
	for _, change := range []string{
		"views",
		"partner-project",
		"retained-uid",
	} {
		t.Run(change, func(t *testing.T) {
			db.LoadAndAssertFixtures(t)
			actor := &user.User{ID: 1}
			setup := db.NewSession()
			_, err := setup.ID(1).Cols("uid").Update(&Task{UID: "retained-partner"})
			require.NoError(t, err)
			require.NoError(t, (&TaskRelation{
				TaskID:       2,
				OtherTaskID:  1,
				RelationKind: RelationKindParenttask,
			}).Create(setup, actor))
			require.NoError(t, setup.Commit())
			events.CleanupPending(setup)
			require.NoError(t, setup.Close())
			attempts := 0
			open := func(ctx context.Context) (*xorm.Session, error) {
				// Independent committed writer changes identity after advisory discovery.
				writer, err := db.NewCalDAVSession(ctx)
				if err != nil {
					return nil, err
				}
				defer writer.Close()
				defer events.CleanupPending(writer)
				attempts++
				switch change {
				case "views":
					_, err = writer.Insert(&ProjectView{
						ProjectID: 1,
						Title:     "external view churn",
					})
				case "partner-project":
					projectID := int64(10)
					if attempts%2 == 0 {
						projectID = 1
					}
					err = (&Task{
						ID:        1,
						ProjectID: projectID,
						Title:     "external partner move",
					}).Update(writer, actor)
				case "retained-uid":
					first, second := "former-partner", "retained-partner"
					if attempts%2 == 0 {
						first, second = second, first
					}
					_, err = writer.ID(1).Cols("uid").Update(&Task{UID: first})
					if err == nil {
						_, err = writer.ID(3).Cols("uid").Update(&Task{UID: second})
					}
				}
				if err != nil {
					return nil, err
				}
				if err = writer.Commit(); err != nil {
					return nil, err
				}
				return db.NewCalDAVSession(ctx)
			}
			err = runCalDAVMutation(context.Background(), actor, func(s *xorm.Session) (CalDAVLockSet, error) {
				return DiscoverCalDAVTaskLocks(s, actor, 2, RelatedTaskMap{RelationKindParenttask: []*Task{{UID: "retained-partner"}}})
			}, func(s *xorm.Session) error {
				t.Error("unstable retained set reached persistence")
				_, err := s.ID(2).Cols("title").Update(&Task{Title: "must remain absent"})
				return err
			}, db.NewReadSession, open)
			require.ErrorIs(t, err, ErrCalDAVReselectionExhausted)
			assert.Equal(t, 3, attempts)
			db.AssertExists(t, "tasks", map[string]interface{}{
				"id":    int64(2),
				"title": "task #2 done",
			}, false)
			require.NoError(t, RunCalDAVMutation(context.Background(), actor, caldavTestDiscovery(), func(*xorm.Session) error { return nil }))
		})
	}
}

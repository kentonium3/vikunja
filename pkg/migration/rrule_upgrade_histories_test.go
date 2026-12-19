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

package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/keyvalue"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
	"xorm.io/xorm/schemas"
)

// TestRRuleUpgradeHistories drives the real migration runner (initMigration(x).Migrate(), the
// call migration.Migrate makes on every startup, without its log.Fatalf) over three
// independently restored histories of the connected engine: fresh, populated U and populated
// rrule.7. Run it on each engine with
//
//	mage -v test:filter '20261022220000|20261022220100|TestRRuleUpgradeHistories'
//
// WP04 owns this file and its fixtures; see rrule_upgrade_histories_fixtures_test.go for the
// provenance of the schemas. WP04_PROFILE ("current" or "minimum") and WP04_EXPECT_VERSION (a
// regexp the connection's version string must match) label and gate a run; the gate makes a
// run against the wrong engine fail instead of passing quietly.

func getenvWP04(key string) string { return os.Getenv(key) }

// ---- engine and logging helpers ---------------------------------------------------------

func historiesEngine(t *testing.T) *xorm.Engine {
	t.Helper()
	// Hold the shared test-database lock used by all test packages for this run.
	// WP04 performs no writes to the shared database: only CREATE/DROP DATABASE
	// for its allocated names goes through the guarded administrative path.
	shared, err := db.CreateTestEngine()
	require.NoError(t, err)
	x := isolatedHistoriesEngine(t, shared)
	if os.Getenv("VIKUNJA_TESTS_USE_CONFIG") != "1" {
		config.InitDefaultConfig()
	}
	prev := config.ServiceTimeZone.GetString()
	config.ServiceTimeZone.Set("UTC")
	t.Cleanup(func() { config.ServiceTimeZone.Set(prev) })
	version := engineVersion(t, x)
	versionGate(t, version)
	return x
}

type startupLog struct {
	t   *testing.T
	dir string
}

func captureStartupLog(t *testing.T) *startupLog {
	t.Helper()
	dir := t.TempDir()
	log.ConfigureStandardLogger(true, "file", dir, "INFO", "text")
	t.Cleanup(log.InitLogger)
	return &startupLog{t: t, dir: dir}
}

func (l *startupLog) text() string {
	b, err := os.ReadFile(filepath.Join(l.dir, "standard.log"))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(l.t, err)
	return string(b)
}

// lines returns the log lines containing needle.
func (l *startupLog) lines(needle string) []string {
	var out []string
	for _, line := range strings.Split(l.text(), "\n") {
		if strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	return out
}

// runStartup is one application startup as far as the database goes: the real runner over the
// real registry. initMigration also runs the Postgres schema check the application runs.
func runStartup(x *xorm.Engine) error {
	return initMigration(x).Migrate()
}

func evidence(t *testing.T, kind string, fields map[string]any) {
	t.Helper()
	fields["kind"] = kind
	b, err := json.Marshal(fields)
	require.NoError(t, err)
	t.Logf("WP04-EVIDENCE %s", b)
}

func digestStrings(values []string) string {
	h := sha256.New()
	for _, v := range values {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func registryIDs() []string {
	ids := make([]string, 0, len(migrations))
	for _, m := range migrations {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids
}

func minus(a, b []string) []string {
	in := map[string]bool{}
	for _, v := range b {
		in[v] = true
	}
	var out []string
	for _, v := range a {
		if !in[v] {
			out = append(out, v)
		}
	}
	return out
}

// ---- seeding ------------------------------------------------------------------------------

const sqlTime = "2006-01-02 15:04:05"

func fmtTime(tm time.Time) any {
	if tm.IsZero() {
		return nil
	}
	return tm.UTC().Format(sqlTime)
}

// flagArg is the stored repeats_from_current_date of a recorded-history task: NULL when the
// seed says so, since the historical schema permits it.
func flagArg(tk taskSeed) any {
	if tk.FlagNull {
		return nil
	}
	return tk.FromCurrent
}

func quoteIdent(x *xorm.Engine, name string) string { return x.Quote(name) }

func seedDataset(t *testing.T, x *xorm.Engine, ds *dataset) {
	t.Helper()
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC).Format(sqlTime)
	s := x.NewSession()
	defer s.Close()
	require.NoError(t, s.Begin())
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := s.Exec(append([]any{query}, args...)...)
		require.NoError(t, err, query)
	}
	for _, o := range datasetOwners {
		var zone any
		if o.Zone != nil {
			zone = *o.Zone
		}
		exec("INSERT INTO users (id, username, email, timezone, created, updated) VALUES (?, ?, ?, ?, ?, ?)", o.UserID, o.Username, o.Username+"@example.com", zone, now, now)
		exec("INSERT INTO projects (id, title, owner_id, created, updated) VALUES (?, ?, ?, ?, ?)", o.ProjectID, "wp04 project "+o.Username, o.UserID, now, now)
		exec("INSERT INTO project_ancestors (ancestor_id, project_id, depth) VALUES (?, ?, 0)", o.ProjectID, o.ProjectID)
	}

	idx := quoteIdent(x, "index")
	for _, tk := range ds.tasks {
		var deleted any
		if tk.Deleted {
			deleted = time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC).Format(sqlTime)
		}
		due := fmtTime(tk.due(t))
		switch ds.history {
		case historyU:
			exec("INSERT INTO tasks (id, title, project_id, done, due_date, repeat_after, repeat_mode, priority, "+idx+", created, updated, deleted_at, created_by_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				tk.ID, tk.Title, tk.ProjectID, tk.Done, due, tk.RepeatAfter, tk.RepeatMode, tk.Priority, tk.ID, now, now, deleted, 1)
		default:
			exec("INSERT INTO tasks (id, title, project_id, done, due_date, repeats, repeats_from_current_date, priority, "+idx+", created, updated, deleted_at, created_by_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				tk.ID, tk.Title, tk.ProjectID, tk.Done, due, tk.Rule, flagArg(tk), tk.Priority, tk.ID, now, now, deleted, 1)
		}
	}
	for _, b := range ds.backups {
		exec("INSERT INTO task_repeat_legacy_backup (id, repeat_after, repeat_mode) VALUES (?, ?, ?)", b.ID, b.RepeatAfter, b.RepeatMode)
	}
	for _, r := range ds.records {
		switch r.Surface {
		case "saved_filters.filters":
			exec("INSERT INTO saved_filters (id, filters, title, owner_id, is_favorite, created, updated) VALUES (?, ?, ?, ?, ?, ?, ?)",
				r.ID, r.Before, fmt.Sprintf("wp04 filter %d", r.ID), datasetReaderUser, false, now, now)
		case "project_views.filter":
			exec("INSERT INTO project_views (id, title, project_id, view_kind, filter, position, bucket_configuration_mode, bucket_configuration, created, updated) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				r.ID, fmt.Sprintf("wp04 view %d", r.ID), 1, r.ViewKind, r.Before, 100*r.ID, r.Mode, nil, now, now)
		case "project_views.bucket_configuration":
			exec("INSERT INTO project_views (id, title, project_id, view_kind, filter, position, bucket_configuration_mode, bucket_configuration, created, updated) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				r.ID, fmt.Sprintf("wp04 view %d", r.ID), 1, r.ViewKind, nil, 100*r.ID, r.Mode, r.Before, now, now)
		default:
			t.Fatalf("unknown surface %s", r.Surface)
		}
	}
	// Unrelated rows, columns and indexes that no migration here may touch.
	exec("INSERT INTO labels (id, title, hex_color, created_by_id, created, updated) VALUES (?, ?, ?, ?, ?, ?)", 1, "wp04 label", "ff0000", 1, now, now)
	exec("INSERT INTO label_tasks (id, task_id, label_id, created) VALUES (?, ?, ?, ?)", 1, 1, 1, now)
	exec("INSERT INTO task_comments (id, comment, author_id, task_id, created, updated) VALUES (?, ?, ?, ?, ?, ?)", 1, "wp04 comment", 1, 1, now, now)
	require.NoError(t, s.Commit())
}

// ---- snapshots ------------------------------------------------------------------------------

type tableShape struct {
	Columns []string
	Indexes []string
}

func schemaShapes(t *testing.T, x *xorm.Engine) map[string]tableShape {
	t.Helper()
	metas, err := x.DBMetas()
	require.NoError(t, err)
	out := map[string]tableShape{}
	for _, m := range metas {
		var s tableShape
		for _, c := range m.Columns() {
			s.Columns = append(s.Columns, c.Name+":"+strings.ToLower(c.SQLType.Name))
		}
		for _, i := range m.Indexes {
			cols := append([]string(nil), i.Cols...)
			s.Indexes = append(s.Indexes, fmt.Sprintf("%s(%s)/%d", i.Name, strings.Join(cols, ","), i.Type))
		}
		sort.Strings(s.Columns)
		sort.Strings(s.Indexes)
		out[m.Name] = s
	}
	return out
}

func migrationIDs(t *testing.T, x *xorm.Engine) []string {
	t.Helper()
	rows, err := x.QueryString("SELECT id FROM migration ORDER BY id")
	require.NoError(t, err)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r["id"])
	}
	sort.Strings(out)
	return out
}

func count(t *testing.T, x *xorm.Engine, query string, args ...any) int64 {
	t.Helper()
	rows, err := x.QueryString(append([]any{query}, args...)...)
	require.NoError(t, err, query)
	require.Len(t, rows, 1)
	for _, v := range rows[0] {
		n, err := strconv.ParseInt(v, 10, 64)
		require.NoError(t, err)
		return n
	}
	return 0
}

func tableExists(t *testing.T, x *xorm.Engine, name string) bool {
	t.Helper()
	metas, err := x.DBMetas()
	require.NoError(t, err)
	for _, m := range metas {
		if m.Name == name {
			return true
		}
	}
	return false
}

// tableHashes hashes every row of every table except the ones the migrations here rewrite and the
// ones later upstream migrations change. Those are not even read: on PostgreSQL a cached SELECT * from
// before a migration added columns fails afterwards ("cached plan must not change result type").
func tableHashes(t *testing.T, x *xorm.Engine) map[string]string {
	t.Helper()
	skip := map[string]bool{"tasks": true, "task_repeat_legacy_backup": true, "saved_filters": true, "project_views": true, "migration": true, "tasks_rrule_tmp": true}
	metas, err := x.DBMetas()
	require.NoError(t, err)
	out := map[string]string{}
	for _, m := range metas {
		if skip[m.Name] || changedByLaterUpstream(m.Name) {
			continue
		}
		rows, err := x.QueryString("SELECT * FROM " + x.Quote(m.Name))
		require.NoError(t, err)
		lines := make([]string, 0, len(rows))
		for _, r := range rows {
			keys := make([]string, 0, len(r))
			for k := range r {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b strings.Builder
			for _, k := range keys {
				b.WriteString(k + "=" + r[k] + ";")
			}
			lines = append(lines, b.String())
		}
		sort.Strings(lines)
		out[m.Name] = fmt.Sprintf("%d:%s", len(lines), digestStrings(lines))
	}
	return out
}

func taskCoreRows(t *testing.T, x *xorm.Engine) []string {
	t.Helper()
	q := "SELECT id, title, project_id, done, priority, " + x.Quote("index") + " AS idx, created_by_id, due_date, deleted_at, created, updated FROM tasks ORDER BY id"
	rows, err := x.QueryString(q)
	require.NoError(t, err)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, strings.Join([]string{r["id"], r["title"], r["project_id"], r["done"], r["priority"], r["idx"], r["created_by_id"], r["due_date"], r["deleted_at"], r["created"], r["updated"]}, "|"))
	}
	return out
}

// flagLists is the nullable repeats_from_current_date of every task, split by value, so a
// false that became NULL (or the reverse) is a difference.
type flagLists struct {
	Null  []string
	True  []string
	False []string
}

func flagState(t *testing.T, x *xorm.Engine) flagLists {
	t.Helper()
	ids := func(query string, args ...any) []string {
		rows, err := x.QueryString(append([]any{query}, args...)...)
		require.NoError(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, r["id"])
		}
		return out
	}
	return flagLists{
		Null:  ids("SELECT id FROM tasks WHERE repeats_from_current_date IS NULL ORDER BY id"),
		True:  ids("SELECT id FROM tasks WHERE repeats_from_current_date = ? ORDER BY id", true),
		False: ids("SELECT id FROM tasks WHERE repeats_from_current_date = ? ORDER BY id", false),
	}
}

func recurrenceRows(t *testing.T, x *xorm.Engine) (rules []string, flags flagLists) {
	t.Helper()
	rows, err := x.QueryString("SELECT id, repeats FROM tasks ORDER BY id")
	require.NoError(t, err)
	for _, r := range rows {
		rules = append(rules, r["id"]+"|"+r["repeats"])
	}
	return rules, flagState(t, x)
}

func backupRows(t *testing.T, x *xorm.Engine) []string {
	t.Helper()
	if !tableExists(t, x, "task_repeat_legacy_backup") {
		return nil
	}
	rows, err := x.QueryString("SELECT id, repeat_after, repeat_mode FROM task_repeat_legacy_backup ORDER BY id")
	require.NoError(t, err)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r["id"]+"|"+r["repeat_after"]+"|"+r["repeat_mode"])
	}
	return out
}

func filterRows(t *testing.T, x *xorm.Engine) map[string]string {
	t.Helper()
	out := map[string]string{}
	rows, err := x.QueryString("SELECT id, filters FROM saved_filters ORDER BY id")
	require.NoError(t, err)
	for _, r := range rows {
		out["saved_filters.filters "+r["id"]] = r["filters"]
	}
	rows, err = x.QueryString("SELECT id, filter, bucket_configuration FROM project_views ORDER BY id")
	require.NoError(t, err)
	for _, r := range rows {
		out["project_views.filter "+r["id"]] = r["filter"]
		out["project_views.bucket_configuration "+r["id"]] = r["bucket_configuration"]
	}
	return out
}

// logicalState is the ordered logical state compared across startups and across the
// uninterrupted and interrupted-then-retried upgrades. It never compares database bytes.
type logicalState struct {
	IDs     []string
	Shapes  map[string]tableShape
	Core    []string
	Rules   []string
	Flags   flagLists
	Backups []string
	Filters map[string]string
	Other   map[string]string
}

func postState(t *testing.T, x *xorm.Engine) logicalState {
	t.Helper()
	rules, from := recurrenceRows(t, x)
	return logicalState{
		IDs: migrationIDs(t, x), Shapes: schemaShapes(t, x), Core: taskCoreRows(t, x), Rules: rules, Flags: from,
		Backups: backupRows(t, x), Filters: filterRows(t, x), Other: tableHashes(t, x),
	}
}

func assertIntegrity(t *testing.T, x *xorm.Engine) {
	t.Helper()
	switch x.Dialect().URI().DBType {
	case schemas.SQLITE:
		rows, err := x.QueryString("PRAGMA integrity_check")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		for _, v := range rows[0] {
			assert.Equal(t, "ok", v)
		}
		fk, err := x.QueryString("PRAGMA foreign_key_check")
		require.NoError(t, err)
		assert.Empty(t, fk)
	case schemas.POSTGRES:
		assert.Zero(t, count(t, x, "SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND NOT i.indisvalid"))
	default:
		for _, table := range []string{"tasks", "saved_filters", "project_views", "task_repeat_legacy_backup"} {
			if !tableExists(t, x, table) {
				continue
			}
			rows, err := x.QueryString("CHECK TABLE " + table)
			require.NoError(t, err)
			for _, r := range rows {
				assert.Equal(t, "OK", r["Msg_text"], "CHECK TABLE %s: %v", table, r)
			}
		}
	}
	assert.False(t, tableExists(t, x, "tasks_rrule_tmp"), "rebuild residue: tasks_rrule_tmp")
}

func hasColumn(shape tableShape, name string) bool {
	for _, c := range shape.Columns {
		if strings.HasPrefix(c, name+":") {
			return true
		}
	}
	return false
}

func columnNames(shape tableShape) []string {
	out := make([]string, 0, len(shape.Columns))
	for _, c := range shape.Columns {
		out = append(out, strings.SplitN(c, ":", 2)[0])
	}
	return out
}

// ---- application reads ------------------------------------------------------------------------

type readOutcome struct {
	OK      bool
	IDs     []int64
	Buckets map[string][]int64
	Err     string
}

func idsOf(tasks []*models.Task) []int64 {
	out := make([]int64, 0, len(tasks))
	for _, tk := range tasks {
		out = append(out, tk.ID)
	}
	return out
}

// readRecord executes the application read of a saved filter, project view or bucket
// configuration as the reader user, exactly as the API does through TaskCollection.
func readRecord(t *testing.T, x *xorm.Engine, r recordSeed) readOutcome {
	t.Helper()
	s := x.NewSession()
	require.NoError(t, s.Begin())
	defer s.Close()
	u, err := user.GetUserByID(s, datasetReaderUser)
	require.NoError(t, err)
	tc := &models.TaskCollection{ProjectID: 1}
	if r.Surface == "saved_filters.filters" {
		tc.ProjectID = -r.ID - 1
	} else {
		tc.ProjectViewID = r.ID
	}
	result, _, _, err := tc.ReadAll(s, u, "", 1, 5000)
	if err != nil {
		return readOutcome{Err: err.Error()}
	}
	switch v := result.(type) {
	case []*models.Task:
		return readOutcome{OK: true, IDs: idsOf(v)}
	case []*models.Bucket:
		out := readOutcome{OK: true, Buckets: map[string][]int64{}}
		for _, b := range v {
			out.Buckets[b.Title] = idsOf(b.Tasks)
		}
		return out
	}
	t.Fatalf("unexpected read result %T", result)
	return readOutcome{}
}

// assertReads performs every relevant application read, asserts the ones the record must
// satisfy and records the observed success or failure of the others, with the exact error and
// an operator-visible repair entry only for a read that failed.
func assertReads(t *testing.T, x *xorm.Engine, ds *dataset, stage string) {
	t.Helper()
	readBulk := map[int64]bool{bulkSavedFilterID: true, bulkSavedFilterID + bulkRows - 1: true}
	for _, r := range ds.records {
		if r.Bulk && !readBulk[r.ID] {
			continue
		}
		out := readRecord(t, x, r)
		label := fmt.Sprintf("%s %d", r.Surface, r.ID)
		switch {
		case r.Want != nil:
			require.True(t, out.OK, "%s must read: %s", label, out.Err)
			assert.ElementsMatch(t, r.Want(ds), out.IDs, label)
		case r.WantBuckets != nil:
			require.True(t, out.OK, "%s must read: %s", label, out.Err)
			for title, want := range r.WantBuckets {
				got, ok := out.Buckets[title]
				require.True(t, ok, "%s: bucket %q is missing from %v", label, title, out.Buckets)
				assert.ElementsMatch(t, want(ds), got, "%s bucket %q", label, title)
			}
		}
		fields := map[string]any{"stage": stage, "surface": r.Surface, "record": r.ID, "read_ok": out.OK, "content_digest": digestStrings([]string{r.After})}
		fields["disposition"] = dispositionOf(r, ds.history == historyU)
		if out.OK {
			fields["tasks_returned"] = len(out.IDs)
			if out.Buckets != nil {
				sizes := map[string]int{}
				for k, v := range out.Buckets {
					sizes[k] = len(v)
				}
				fields["bucket_sizes"] = sizes
			}
		} else {
			fields["error"] = out.Err
			fields["repair_entry"] = fmt.Sprintf("%s %d keeps its stored content %q but the application rejects it (%s); an operator must edit it to use repeats or remove the term", r.Surface, r.ID, r.After, out.Err)
		}
		evidence(t, "read-outcome", fields)
	}
}

var legacyTermRe = regexp.MustCompile(`\b(repeat_after|repeat_mode)\b`)

// dispositionOf names what happened to a record, from its fixture declaration, so the operator
// inventory states it explicitly.
func dispositionOf(r recordSeed, converted bool) string {
	switch {
	case r.Disposition != "":
		return r.Disposition
	case converted && r.Translated+r.SortsTranslated > 0 && r.Unsupported > 0:
		return "translated_with_preserved_unsupported"
	case converted && r.Translated+r.SortsTranslated > 0:
		return "translated"
	case r.Unsupported > 0 || legacyTermRe.MatchString(r.After):
		return "preserved_legacy_reference"
	}
	return "no_legacy_term"
}

// ---- common assertions --------------------------------------------------------------------------

var translatedTermRe = regexp.MustCompile(`\brepeats (!=|=) ''`)

// assertRecords compares the stored filter text with the expectation of the history. changed
// reports whether conversion is expected to have run (U) or must not have (recorded history).
func assertRecords(t *testing.T, x *xorm.Engine, ds *dataset, converted bool) {
	t.Helper()
	got := filterRows(t, x)
	changed := 0
	independentTerms := 0
	for _, r := range ds.records {
		key := fmt.Sprintf("%s %d", r.Surface, r.ID)
		stored := got[key]
		want := r.Before
		if converted {
			want = r.After
		}
		if want == r.Before {
			require.Equal(t, want, stored, key+" must keep its stored text exactly")
		} else {
			require.JSONEq(t, want, stored, key)
			changed++
			independentTerms += len(translatedTermRe.FindAllString(stored, -1)) - len(translatedTermRe.FindAllString(r.Before, -1))
		}
	}
	if !converted {
		assert.Zero(t, changed)
		return
	}
	translatedRecords, unsupportedRecords, terms := 0, 0, 0
	for _, r := range ds.records {
		if r.Translated+r.SortsTranslated > 0 {
			translatedRecords++
		}
		if r.Unsupported > 0 {
			unsupportedRecords++
		}
		terms += r.Translated
	}
	assert.Equal(t, translatedRecords, changed, "distinct records changed by the conversion")
	assert.Equal(t, terms, independentTerms, "filter terms translated, counted from the stored text")
	evidence(t, "filter-counts", map[string]any{
		"translated_terms": terms, "distinct_records_translated": translatedRecords, "distinct_records_with_unsupported": unsupportedRecords,
	})
}

// assertConversionLog checks the migration summary units and the exact warning set.
func assertConversionLog(t *testing.T, lg *startupLog, ds *dataset) {
	t.Helper()
	filters, sorts, unsupported := 0, 0, 0
	var warnings []string
	for _, r := range ds.records {
		filters += r.FilterStrings
		sorts += r.SortsTranslated
		unsupported += r.Unsupported
		warnings = append(warnings, r.Warnings...)
	}
	summary := fmt.Sprintf("Repeat filter migration: %d filters translated, %d sorts translated, %d terms left untranslated", filters, sorts, unsupported)
	assert.Contains(t, lg.text(), summary)
	var gotWarnings []string
	for _, line := range lg.lines("Repeat filter migration: ") {
		if i := strings.Index(line, "Repeat filter migration: "); i >= 0 && strings.Contains(line, "untranslated") && !strings.Contains(line, "terms left untranslated") {
			msg := strings.TrimSpace(line[i+len("Repeat filter migration: "):])
			msg = strings.Trim(msg, `"`)
			gotWarnings = append(gotWarnings, msg)
		}
	}
	sort.Strings(warnings)
	sort.Strings(gotWarnings)
	assert.Equal(t, warnings, gotWarnings, "conversion warnings")
	// Terms and affected records are different units: count the distinct records the warnings name
	// and require both the fixture's term total and its record total, which differ by design.
	recordRe := regexp.MustCompile(`^((?:saved filter|project view) \d+)`)
	affected := map[string]bool{}
	for _, w := range gotWarnings {
		m := recordRe.FindStringSubmatch(w)
		require.NotNil(t, m, w)
		affected[m[1]] = true
	}
	wantAffected := 0
	for _, r := range ds.records {
		if r.Unsupported > 0 {
			wantAffected++
		}
	}
	assert.Len(t, gotWarnings, unsupported, "terms left untranslated")
	assert.Len(t, affected, wantAffected, "distinct records with an untranslated term")
	assert.Greater(t, unsupported, wantAffected, "the fixture must hold a record with more than one unsupported term")
	evidence(t, "summary-units", map[string]any{"filters_translated": filters, "sorts_translated": sorts, "terms_untranslated": unsupported, "warnings": len(warnings)})
}

func expectedBackups(ds *dataset) []string {
	var out []string
	for _, tk := range ds.eligible() {
		out = append(out, fmt.Sprintf("%d|%d|%d", tk.ID, tk.RepeatAfter, tk.RepeatMode))
	}
	return out
}

// upstreamLaterMigrations are upstream migrations newer than both fixtures, with the tables they
// change. An inbound that brings a new upstream migration fails here until it is checked against
// the RRULE upgrade and listed.
var upstreamLaterMigrations = []struct {
	id     string
	tables []string
}{
	{"20261104201606", []string{"webhooks"}},                                // webhook enabled flag and owner
	{"20261206170618", []string{"task_references"}},                         // new table for external links
	{"20261211102651", []string{"teams"}},                                   // index teams.external_id
	{"20261215120000", []string{"team_projects", "user_invite_link_teams"}}, // delete shares of deleted teams
	{"20261217124825", []string{"totp"}},                                    // one authenticator per user
	{"20261217124826", []string{"webhooks"}},                                // disable webhooks whose owners lost access
	{"20261217124827", []string{"users"}},                                   // trim display names to 250 characters
}

func upstreamAfterFixture(t *testing.T, _ preState) []string {
	t.Helper()
	ids := make([]string, 0, len(upstreamLaterMigrations))
	for _, m := range upstreamLaterMigrations {
		ids = append(ids, m.id)
	}
	return ids
}

func changedByLaterUpstream(table string) bool {
	for _, m := range upstreamLaterMigrations {
		if slices.Contains(m.tables, table) {
			return true
		}
	}
	return false
}

// withoutLaterUpstream drops the tables later upstream migrations change.
func withoutLaterUpstream(shapes map[string]tableShape) map[string]tableShape {
	out := make(map[string]tableShape, len(shapes))
	for name, shape := range shapes {
		if !changedByLaterUpstream(name) {
			out[name] = shape
		}
	}
	return out
}

// assertConvertedU checks a populated-U database after its conversion: rules, flags, backups,
// filters, schema, unrelated data.
func assertConvertedU(t *testing.T, x *xorm.Engine, ds *dataset, pre preState) {
	t.Helper()
	post := postState(t, x)

	assert.Equal(t, 1, countOf(post.IDs, rruleIDFirst), rruleIDFirst)
	assert.Equal(t, 1, countOf(post.IDs, rruleIDFilters), rruleIDFilters)
	assert.Equal(t, 1, countOf(post.IDs, laterUpstreamID))
	added := append([]string{rruleIDFirst, rruleIDFilters}, upstreamAfterFixture(t, pre)...)
	assert.ElementsMatch(t, append(append([]string(nil), pre.IDs...), added...), post.IDs, "only the two RRULE IDs and newer upstream IDs were added")

	var wantRules, wantFrom []string
	for _, tk := range ds.tasks {
		wantRules = append(wantRules, fmt.Sprintf("%d|%s", tk.ID, tk.Rule))
		if tk.FromCurrent {
			wantFrom = append(wantFrom, strconv.FormatInt(tk.ID, 10))
		}
	}
	assert.Equal(t, wantRules, post.Rules, "recurrence rules")
	assert.Equal(t, wantFrom, post.Flags.True, "from-current flags")
	assert.Zero(t, count(t, x, "SELECT count(*) FROM tasks WHERE repeats IS NULL"), "NULL repeats were normalised")
	assert.Equal(t, pre.Core, post.Core, "core task columns")

	assert.Equal(t, expectedBackups(ds), post.Backups, "one exact backup row per eligible task")
	assert.Equal(t, int64(len(post.Backups)), count(t, x, "SELECT count(DISTINCT id) FROM task_repeat_legacy_backup"))

	taskShape := post.Shapes["tasks"]
	assert.False(t, hasColumn(taskShape, "repeat_after"))
	assert.False(t, hasColumn(taskShape, "repeat_mode"))
	assert.True(t, hasColumn(taskShape, "repeats"))
	assert.True(t, hasColumn(taskShape, "repeats_from_current_date"))
	var wantCols []string
	for _, c := range columnNames(pre.Shapes["tasks"]) {
		if c != "repeat_after" && c != "repeat_mode" {
			wantCols = append(wantCols, c)
		}
	}
	wantCols = append(wantCols, "repeats", "repeats_from_current_date")
	assert.ElementsMatch(t, wantCols, columnNames(taskShape), "tasks columns")
	var wantIdx []string
	for _, i := range pre.Shapes["tasks"].Indexes {
		if !strings.Contains(i, "repeat_after") && !strings.Contains(i, "repeat_mode") {
			wantIdx = append(wantIdx, i)
		}
	}
	assert.ElementsMatch(t, wantIdx, taskShape.Indexes, "tasks indexes (legacy repeat index dropped, all others kept)")
	for name, shape := range pre.Shapes {
		if name == "tasks" || name == "migration" || changedByLaterUpstream(name) {
			continue
		}
		assert.Equal(t, shape, post.Shapes[name], "unrelated table %s changed shape", name)
	}
	assert.Equal(t, pre.Other, post.Other, "unrelated rows changed")
	assertIntegrity(t, x)
}

func countOf(ids []string, id string) int {
	n := 0
	for _, v := range ids {
		if v == id {
			n++
		}
	}
	return n
}

type preState struct {
	IDs    []string
	Shapes map[string]tableShape
	Core   []string
	Other  map[string]string
	Rows   int64
	// Flags and Filters are captured before the startup, for whole-state comparison.
	Flags   flagLists
	Filters map[string]string
}

func capturePre(t *testing.T, x *xorm.Engine) preState {
	t.Helper()
	return preState{
		IDs: migrationIDs(t, x), Shapes: schemaShapes(t, x), Core: taskCoreRows(t, x), Other: tableHashes(t, x),
		Rows: count(t, x, "SELECT count(*) FROM tasks"), Filters: filterRows(t, x),
	}
}

func prepareHistory(t *testing.T, x *xorm.Engine, ds *dataset) preState {
	t.Helper()
	ids, blob := restoreHistory(t, x, ds.history)
	seedDataset(t, x, ds)
	pre := capturePre(t, x)
	evidence(t, "pre-upgrade", map[string]any{
		"history": ds.history, "engine": fixtureFamily(t, x), "version": engineVersion(t, x), "profile": getenvWP04("WP04_PROFILE"),
		"fixture_sha256": blob.sha256, "fixture_raw_sha256": blob.rawSHA256, "fixture_u_revision": fixtureUSourceRevision, "fixture_r7_revision": fixtureR7SourceRevision,
		"fixture_construction": fixtureConstruction, "fixture_introspection_images": fixtureImageDigests, "pre_ids_count": len(pre.IDs), "pre_ids_digest": digestStrings(pre.IDs),
		"has_20261022220000": countOf(pre.IDs, rruleIDFirst), "has_20261022220100": countOf(pre.IDs, rruleIDFilters), "has_20261112082349": countOf(pre.IDs, laterUpstreamID),
		"restored_ids_from_fixture": len(ids), "task_rows": pre.Rows, "eligible_recurrence_rows": len(ds.eligible()), "filter_records": len(ds.records),
	})
	return pre
}

// ---- the tests ---------------------------------------------------------------------------------

func TestRRuleUpgradeHistories(t *testing.T) {
	t.Cleanup(func() { testFailAfter20261022220000 = "" })
	events.Fake()
	keyvalue.InitStorage() // the application layer reads the license state from it

	t.Run("fresh", func(t *testing.T) {
		x := historiesEngine(t)
		ids, blob := restoreHistory(t, x, historyFresh)
		require.Empty(t, ids)
		_ = blob
		evidence(t, "pre-upgrade", map[string]any{
			"history": historyFresh, "engine": fixtureFamily(t, x), "version": engineVersion(t, x), "profile": getenvWP04("WP04_PROFILE"),
			"fixture": "empty database, no schema, no history", "pre_ids_count": 0,
		})
		require.Empty(t, schemaShapes(t, x), "a fresh history starts without any table")

		var afterFirst logicalState
		var appTask appTaskIdentity
		t.Run("startup_1", func(t *testing.T) {
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			_ = lg
			shapes := schemaShapes(t, x)
			tasks := shapes["tasks"]
			assert.True(t, hasColumn(tasks, "repeats"))
			assert.True(t, hasColumn(tasks, "repeats_from_current_date"))
			assert.False(t, hasColumn(tasks, "repeat_after"))
			assert.False(t, hasColumn(tasks, "repeat_mode"))
			ids := migrationIDs(t, x)
			for _, id := range registryIDs() {
				assert.Equal(t, 1, countOf(ids, id), "registered ID %s recorded once", id)
			}
			assert.Equal(t, 1, countOf(ids, rruleIDFirst))
			assert.Equal(t, 1, countOf(ids, rruleIDFilters))
			evidence(t, "fresh-state", map[string]any{
				"backup_table_present_not_a_claim": tableExists(t, x, "task_repeat_legacy_backup"), "ids_digest": digestStrings(ids), "ids_count": len(ids),
			})
			assertIntegrity(t, x)
			appTask = exerciseApplication(t, x)
			afterFirst = postState(t, x)
		})
		t.Run("startup_2", func(t *testing.T) {
			require.NotEmpty(t, afterFirst.IDs, "startup_1 must have succeeded")
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			assert.Empty(t, lg.lines("RRULE migration:"), "no conversion replay")
			assert.Empty(t, lg.lines("Repeat filter migration:"), "no filter replay")
			second := postState(t, x)
			assert.Equal(t, afterFirst, second, "state after the second startup")
			assertIntegrity(t, x)
			assertApplicationTask(t, x, appTask)
		})
	})

	t.Run("populated_U", func(t *testing.T) {
		x := historiesEngine(t)
		ds := buildUDataset(loadLegacyRepeatCases20261022220000(t))
		require.Greater(t, len(ds.eligible()), 500, "more eligible rows than one conversion page")
		pre := prepareHistory(t, x, ds)
		assert.Equal(t, 0, countOf(pre.IDs, rruleIDFirst))
		assert.Equal(t, 0, countOf(pre.IDs, rruleIDFilters))
		assert.Equal(t, 1, countOf(pre.IDs, laterUpstreamID), "later IDs are recorded already")
		assert.ElementsMatch(t, append([]string{rruleIDFirst, rruleIDFilters}, upstreamAfterFixture(t, pre)...), minus(registryIDs(), pre.IDs), "pending: the two RRULE IDs and upstream IDs newer than the fixture")
		assert.True(t, hasColumn(pre.Shapes["tasks"], "repeat_after"), "authentic U schema has the legacy columns")
		// The oracle branches on the pre-upgrade record: the filter ID is missing, so conversion,
		// preservation, warnings, counts and readback are all expected below.

		var afterFirst logicalState
		t.Run("startup_1", func(t *testing.T) {
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			assertConvertedU(t, x, ds, pre)
			assertRecords(t, x, ds, true)
			assertConversionLog(t, lg, ds)
			processed := fmt.Sprintf("RRULE migration: %d legacy-repeat task(s) processed", len(ds.eligible()))
			assert.Contains(t, lg.text(), processed)
			assertReads(t, x, ds, "startup_1")
			afterFirst = postState(t, x)
		})
		t.Run("startup_2", func(t *testing.T) {
			require.NotEmpty(t, afterFirst.IDs, "startup_1 must have succeeded")
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			assert.Empty(t, lg.lines("RRULE migration:"), "no conversion replay")
			assert.Empty(t, lg.lines("Repeat filter migration:"), "no filter replay")
			assert.Equal(t, afterFirst, postState(t, x), "state after the second startup")
			assertIntegrity(t, x)
			assertReads(t, x, ds, "startup_2")
		})
	})

	t.Run("populated_rrule7", func(t *testing.T) {
		x := historiesEngine(t)
		ds := buildR7Dataset()
		pre := prepareHistory(t, x, ds)
		pre.Flags = flagState(t, x)
		assert.Equal(t, 1, countOf(pre.IDs, rruleIDFirst))
		assert.Equal(t, 1, countOf(pre.IDs, rruleIDFilters))
		assert.False(t, hasColumn(pre.Shapes["tasks"], "repeat_after"))
		assert.False(t, hasColumn(pre.Shapes["tasks"], "repeat_mode"))
		pending := minus(registryIDs(), pre.IDs)
		evidence(t, "pending-migrations", map[string]any{"history": historyRRule7, "pending": pending})
		assert.ElementsMatch(t, upstreamAfterFixture(t, pre), pending, "only later upstream migrations are pending for a recorded rrule.7 history")

		var afterFirst logicalState
		t.Run("startup_1", func(t *testing.T) {
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			assert.Empty(t, lg.lines("RRULE migration:"), "no conversion replay")
			assert.Empty(t, lg.lines("Repeat filter migration:"), "no filter replay")
			post := postState(t, x)
			assert.ElementsMatch(t, append(append([]string(nil), pre.IDs...), upstreamAfterFixture(t, pre)...), post.IDs, "both IDs once, only later upstream IDs added")
			assert.Equal(t, 1, countOf(post.IDs, rruleIDFirst))
			assert.Equal(t, 1, countOf(post.IDs, rruleIDFilters))
			assert.Equal(t, withoutLaterUpstream(pre.Shapes), withoutLaterUpstream(post.Shapes), "schema")
			assert.Equal(t, pre.Core, post.Core)
			assert.Equal(t, pre.Other, post.Other, "unrelated rows")
			var wantRules, wantBackups []string
			var wantFlags flagLists
			for _, tk := range ds.tasks {
				wantRules = append(wantRules, fmt.Sprintf("%d|%s", tk.ID, tk.Rule))
				id := strconv.FormatInt(tk.ID, 10)
				switch {
				case tk.FlagNull:
					wantFlags.Null = append(wantFlags.Null, id)
				case tk.FromCurrent:
					wantFlags.True = append(wantFlags.True, id)
				default:
					wantFlags.False = append(wantFlags.False, id)
				}
			}
			for _, b := range ds.backups {
				wantBackups = append(wantBackups, fmt.Sprintf("%d|%d|%d", b.ID, b.RepeatAfter, b.RepeatMode))
			}
			sort.Strings(wantBackups)
			assert.Equal(t, wantRules, post.Rules, "raw rules exact")
			assert.Equal(t, wantFlags, post.Flags, "nullable flag of every task exact against the seed")
			assert.Equal(t, pre.Flags, post.Flags, "nullable flag of every task unchanged by the startup")
			assert.Equal(t, pre.Filters, post.Filters, "the complete filter/view/bucket map is unchanged; an extra or missing row is a difference")
			gotBackups := append([]string(nil), post.Backups...)
			sort.Strings(gotBackups)
			assert.Equal(t, wantBackups, gotBackups, "backup rows exact")
			for _, tk := range ds.tasks {
				if tk.Rule == "" {
					assert.Zero(t, count(t, x, "SELECT count(*) FROM tasks WHERE id = ? AND repeats <> ''", tk.ID), "no recurrence on nonrecurring task %d", tk.ID)
				}
			}
			assertRecords(t, x, ds, false)
			assertIntegrity(t, x)
			assertReads(t, x, ds, "startup_1")
			afterFirst = post
		})
		t.Run("startup_2", func(t *testing.T) {
			require.NotEmpty(t, afterFirst.IDs, "startup_1 must have succeeded")
			lg := captureStartupLog(t)
			require.NoError(t, runStartup(x))
			assert.Empty(t, lg.lines("RRULE migration:"))
			assert.Empty(t, lg.lines("Repeat filter migration:"))
			assert.Equal(t, afterFirst, postState(t, x), "state after the second startup")
			assertIntegrity(t, x)
			assertReads(t, x, ds, "startup_2")
		})
	})

	t.Run("populated_U_after_backup_page_retry", func(t *testing.T) {
		x := historiesEngine(t)
		ds := buildUDataset(loadLegacyRepeatCases20261022220000(t))

		// The reference: an uninterrupted upgrade of an independently restored populated U.
		prepareHistory(t, x, ds)
		refLog := captureStartupLog(t)
		require.NoError(t, runStartup(x))
		reference := postState(t, x)
		refSummary := refLog.lines("Repeat filter migration: ")
		refProcessed := refLog.lines("RRULE migration: ")

		// The interrupted run, on a fresh independent restore.
		x = historiesEngine(t)
		pre := prepareHistory(t, x, ds)
		eligible := ds.eligible()
		require.Greater(t, len(eligible), rruleBatchSize20261022220000)
		firstPage := eligible[:rruleBatchSize20261022220000]

		t.Cleanup(func() { testFailAfter20261022220000 = "" })
		testFailAfter20261022220000 = "after-backup-page"
		failLog := captureStartupLog(t)
		err := runStartup(x)
		testFailAfter20261022220000 = ""
		require.Error(t, err)
		require.ErrorContains(t, err, "injected failure at after-backup-page")
		_ = failLog

		mid := postState(t, x)
		assert.Equal(t, pre.IDs, mid.IDs, "neither RRULE ID is recorded and every later ID remains")
		assert.Zero(t, countOf(mid.IDs, rruleIDFirst))
		assert.Zero(t, countOf(mid.IDs, rruleIDFilters))
		var wantBackup []string
		for _, tk := range firstPage {
			wantBackup = append(wantBackup, fmt.Sprintf("%d|%d|%d", tk.ID, tk.RepeatAfter, tk.RepeatMode))
		}
		assert.Equal(t, wantBackup, mid.Backups, "first-page backup holds the exact originals, one row per task")
		assert.Equal(t, int64(len(wantBackup)), count(t, x, "SELECT count(DISTINCT id) FROM task_repeat_legacy_backup"))
		assert.Zero(t, count(t, x, "SELECT count(*) FROM tasks WHERE repeats IS NOT NULL AND repeats <> ''"), "no page recurrence was converted")
		assert.Zero(t, count(t, x, "SELECT count(*) FROM tasks WHERE repeats_from_current_date = ?", true))
		legacyShape := pre.Shapes["tasks"]
		midTasks := mid.Shapes["tasks"]
		assert.True(t, hasColumn(midTasks, "repeat_after") && hasColumn(midTasks, "repeat_mode"), "legacy columns remain")
		assert.ElementsMatch(t, legacyShape.Indexes, midTasks.Indexes, "every task index, the legacy repeat index included, is intact at the interruption")
		var added []string
		for _, c := range columnNames(midTasks) {
			if !hasColumn(legacyShape, c) {
				added = append(added, c)
			}
		}
		sort.Strings(added)
		assert.Equal(t, []string{"repeats", "repeats_from_current_date"}, added, "partial RRULE schema added by the interrupted run")
		evidence(t, "interrupted-state", map[string]any{"failure": err.Error(), "partial_schema_columns": added, "backup_rows": len(mid.Backups), "first_page_rows": len(firstPage)})
		for _, r := range ds.records {
			assert.Equal(t, r.Before, mid.Filters[fmt.Sprintf("%s %d", r.Surface, r.ID)], "%s %d is original", r.Surface, r.ID)
		}
		assert.Equal(t, pre.Core, mid.Core, "core task columns")
		assert.Equal(t, pre.Other, mid.Other, "unrelated rows")
		for name, shape := range pre.Shapes {
			if name == "tasks" {
				continue
			}
			assert.Equal(t, shape, mid.Shapes[name], "unrelated table %s", name)
		}
		var legacyValues []string
		rows, qerr := x.QueryString("SELECT id, repeat_after, repeat_mode FROM tasks ORDER BY id")
		require.NoError(t, qerr)
		for _, r := range rows {
			legacyValues = append(legacyValues, r["id"]+"|"+r["repeat_after"]+"|"+r["repeat_mode"])
		}
		var wantLegacy []string
		for _, tk := range ds.tasks {
			wantLegacy = append(wantLegacy, fmt.Sprintf("%d|%d|%d", tk.ID, tk.RepeatAfter, tk.RepeatMode))
		}
		assert.Equal(t, wantLegacy, legacyValues, "legacy values intact")
		assertIntegrity(t, x)

		// Retry the same database: no restore, no manual repair.
		retryLog := captureStartupLog(t)
		require.NoError(t, runStartup(x))
		retried := postState(t, x)
		assert.Equal(t, reference, retried, "the retried upgrade equals the uninterrupted one")
		assertConvertedU(t, x, ds, pre)
		assertRecords(t, x, ds, true)
		assertConversionLog(t, retryLog, ds)
		assert.Equal(t, normaliseTimes(refSummary), normaliseTimes(retryLog.lines("Repeat filter migration: ")), "filter summary and warnings equal the uninterrupted run")
		assert.Equal(t, normaliseTimes(refProcessed), normaliseTimes(retryLog.lines("RRULE migration: ")), "conversion summary equals the uninterrupted run")
		assertReads(t, x, ds, "retry")

		// Second successful startup stays stable.
		secondLog := captureStartupLog(t)
		require.NoError(t, runStartup(x))
		assert.Empty(t, secondLog.lines("RRULE migration:"))
		assert.Empty(t, secondLog.lines("Repeat filter migration:"))
		assert.Equal(t, retried, postState(t, x))
		assertIntegrity(t, x)
	})
}

var logTimeRe = regexp.MustCompile(`time=\S+ `)

func normaliseTimes(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, logTimeRe.ReplaceAllString(l, ""))
	}
	return out
}

// exerciseApplication creates, reads and completes a recurring task through the application
// on a freshly initialised database.
type appTaskIdentity struct {
	ProjectID int64
	TaskID    int64
	WantDue   time.Time
	Rule      string
}

// assertApplicationTask reads the recurring task completed on the fresh database back
// through the application and requires its rule and advanced due date.
func assertApplicationTask(t *testing.T, x *xorm.Engine, id appTaskIdentity) {
	t.Helper()
	require.NotZero(t, id.TaskID, "startup_1 must have created the task")
	s := x.NewSession()
	require.NoError(t, s.Begin())
	defer s.Close()
	u, err := user.GetUserByID(s, 1)
	require.NoError(t, err)
	tc := &models.TaskCollection{ProjectID: id.ProjectID}
	result, _, _, err := tc.ReadAll(s, u, "", 1, 50)
	require.NoError(t, err)
	tasks, ok := result.([]*models.Task)
	require.True(t, ok)
	require.Len(t, tasks, 1)
	assert.Equal(t, id.TaskID, tasks[0].ID)
	assert.Equal(t, id.Rule, tasks[0].Repeats)
	assert.False(t, tasks[0].Done)
	assert.Equal(t, id.WantDue.Unix(), tasks[0].DueDate.Unix(), "the advanced due date survives the restart")
	evidence(t, "fresh-application-after-restart", map[string]any{"task": id.TaskID, "due_unix": id.WantDue.Unix(), "read": true})
}

func exerciseApplication(t *testing.T, x *xorm.Engine) appTaskIdentity {
	t.Helper()
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC).Format(sqlTime)
	_, err := x.Exec("INSERT INTO users (id, username, email, timezone, created, updated) VALUES (?, ?, ?, ?, ?, ?)", 1, "wp04-fresh", "wp04-fresh@example.com", "UTC", now, now)
	require.NoError(t, err)

	s := x.NewSession()
	require.NoError(t, s.Begin())
	defer s.Close()
	u, err := user.GetUserByID(s, 1)
	require.NoError(t, err)
	project := &models.Project{Title: "fresh recurrence"}
	require.NoError(t, project.Create(s, u))
	require.NoError(t, s.Commit())

	due := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	task := &models.Task{Title: "recurring", ProjectID: project.ID, Repeats: "FREQ=DAILY;INTERVAL=1", DueDate: due}
	require.NoError(t, task.Create(s, u))
	require.NoError(t, s.Commit())

	tc := &models.TaskCollection{ProjectID: project.ID}
	result, _, _, err := tc.ReadAll(s, u, "", 1, 50)
	require.NoError(t, err)
	tasks, ok := result.([]*models.Task)
	require.True(t, ok)
	require.Len(t, tasks, 1)
	assert.Equal(t, "FREQ=DAILY;INTERVAL=1", tasks[0].Repeats)

	done := &models.Task{ID: task.ID, Title: task.Title, ProjectID: project.ID, Repeats: task.Repeats, DueDate: due, Done: true}
	require.NoError(t, done.Update(s, u))
	require.NoError(t, s.Commit())
	reloaded := &models.Task{}
	found, err := s.ID(task.ID).Get(reloaded)
	require.NoError(t, err)
	require.True(t, found)
	assert.False(t, reloaded.Done, "a recurring task completes into its next occurrence")
	assert.Equal(t, due.AddDate(0, 0, 1).Unix(), reloaded.DueDate.Unix(), "completion advanced the due date by the rule")
	evidence(t, "fresh-application", map[string]any{"created": true, "read": true, "completed_due_advanced": true})
	return appTaskIdentity{ProjectID: project.ID, TaskID: task.ID, WantDue: due.AddDate(0, 0, 1), Rule: task.Repeats}
}

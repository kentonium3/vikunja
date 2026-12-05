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
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
	"xorm.io/xorm/contexts"
	"xorm.io/xorm/names"
	"xorm.io/xorm/schemas"
)

var wp04Name = regexp.MustCompile(`^wp04_[0-9a-f]{32}$`)
var wp04DestructiveSQL = regexp.MustCompile(`(?i)\b(?:DROP\s+(?:SCHEMA|TABLE|DATABASE)|TRUNCATE)\b`)

// wp04AdminGuard confines every statement on the separate maintenance engine to
// this run's allocated database. The scoped backend termination is needed only
// for PostgreSQL cleanup after DROP reports that the database is in use.
type wp04AdminGuard struct {
	name, quoted string
	postgres     bool
}

const wp04TerminateSQL = "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()"

func (g *wp04AdminGuard) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if wp04Name.MatchString(g.name) {
		create := "CREATE DATABASE " + g.quoted
		if g.postgres {
			create += " TEMPLATE template0"
		}
		if len(c.Args) == 0 && (c.SQL == create || c.SQL == "DROP DATABASE "+g.quoted) {
			return c.Ctx, nil
		}
		if g.postgres && c.SQL == wp04TerminateSQL && len(c.Args) == 1 && c.Args[0] == g.name {
			return c.Ctx, nil
		}
	}
	return nil, fmt.Errorf("WP04 admin guard rejected statement %q", c.SQL)
}
func (g *wp04AdminGuard) AfterProcess(*contexts.ContextHook) error { return nil }

func dropWP04Database(admin *xorm.Engine, target, shared string) error {
	if !wp04Name.MatchString(target) || strings.EqualFold(target, shared) {
		return fmt.Errorf("refusing to destroy non-isolated database %q", target)
	}
	if strings.EqualFold(target, admin.Dialect().URI().DBName) {
		return fmt.Errorf("refusing to destroy the administrative database %q", target)
	}
	for attempt := 0; attempt < 3; attempt++ {
		_, err := admin.Exec("DROP " + "DATABASE " + admin.Quote(target))
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if admin.Dialect().URI().DBType != schemas.POSTGRES || !errors.As(err, &pgErr) || pgErr.Code != "55006" || attempt == 2 {
			return err
		}
		if _, err = admin.Exec(wp04TerminateSQL, target); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

func wp04TargetDSN(driverType schemas.DBType, dsn, name string) (string, error) {
	if driverType == schemas.POSTGRES {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		u.Path = "/" + name
		u.RawPath = ""
		u.RawQuery, err = wp04FilterDSNQuery(u.RawQuery)
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}
	_, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", err
	}
	// Match the driver's database separator, allowing slashes in credentials
	// and Unix socket addresses. Only look for a query after that separator.
	separator := strings.LastIndexByte(dsn, '/')
	base := dsn[:separator+1] + url.PathEscape(name)
	if separator < 0 { // The driver accepts an empty DSN.
		base = "/" + url.PathEscape(name)
	}
	_, rawQuery, hasQuery := strings.Cut(dsn[separator+1:], "?")
	if !hasQuery {
		return base, nil
	}
	query, err := wp04FilterDSNQuery(rawQuery)
	if err != nil {
		return "", err
	}
	return base + "?" + query, nil
}

// Preserve raw values: pgx interprets '+' literally in runtime parameters.
func wp04FilterDSNQuery(raw string) (string, error) {
	var kept []string
	for _, pair := range strings.Split(raw, "&") {
		key, _, _ := strings.Cut(pair, "=")
		decoded, err := url.QueryUnescape(key)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(decoded, "dbname") && !strings.EqualFold(decoded, "database") {
			kept = append(kept, pair)
		}
	}
	return strings.Join(kept, "&"), nil
}

func isolatedHistoriesEngine(t *testing.T, admin *xorm.Engine) *xorm.Engine {
	t.Helper()
	var random [16]byte
	_, err := rand.Read(random[:])
	require.NoError(t, err)
	name := "wp04_" + hex.EncodeToString(random[:])
	driver, dsn := admin.DriverName(), admin.DataSourceName()
	var x *xorm.Engine
	switch admin.Dialect().URI().DBType {
	case schemas.SQLITE:
		x, err = xorm.NewEngine("sqlite3", filepath.Join(t.TempDir(), name+".db")+"?_busy_timeout=5000&_journal_mode=WAL")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, x.Close()) })
	case schemas.POSTGRES, schemas.MYSQL:
		shared := config.DatabaseDatabase.GetString()
		require.NotEqual(t, strings.ToLower(shared), name)
		require.NotEqual(t, strings.ToLower(admin.Dialect().URI().DBName), name)
		// A dedicated engine allows the guard to remain installed for its entire lifetime.
		admin, err = xorm.NewEngine(driver, dsn)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, admin.Close()) })
		postgres := admin.Dialect().URI().DBType == schemas.POSTGRES
		admin.AddHook(&wp04AdminGuard{name: name, quoted: admin.Quote(name), postgres: postgres})
		create := "CREATE DATABASE " + admin.Quote(name)
		if postgres {
			create += " TEMPLATE template0"
		}
		_, err = admin.Exec(create)
		require.NoError(t, err)
		// Register before any subsequent operation can fail.
		t.Cleanup(func() {
			if x != nil {
				if closeErr := x.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}
			if dropErr := dropWP04Database(admin, name, shared); dropErr != nil {
				t.Error(dropErr)
			}
		})
		dsn, err = wp04TargetDSN(admin.Dialect().URI().DBType, dsn, name)
		require.NoError(t, err)
		x, err = xorm.NewEngine(driver, dsn)
		require.NoError(t, err)
		require.NoError(t, x.Ping())
		query := "SELECT DATABASE()"
		if postgres {
			query = "SELECT current_database()"
		}
		var actual string
		found, err := x.SQL(query).Get(&actual)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, name, actual, "isolated connection reached the wrong database")
		if admin.Dialect().URI().DBType == schemas.POSTGRES {
			schema := config.DatabaseSchema.GetString()
			if schema != "" && schema != "public" {
				_, err = x.Exec("CREATE SCHEMA " + x.Quote(schema))
				require.NoError(t, err)
			}
			x.SetSchema(schema)
			var available bool
			_, err = x.SQL("SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'pg_search')").Get(&available)
			require.NoError(t, err)
			if available {
				_, err = x.Exec("CREATE EXTENSION IF NOT EXISTS pg_search CASCADE")
				require.NoError(t, err)
			}
		}
	default:
		t.Fatalf("unsupported history database dialect %s", admin.Dialect().URI().DBType)
	}
	x.SetMapper(names.GonicMapper{})
	x.SetTZLocation(config.GetTimeZone())
	x.SetTZDatabase(time.UTC)
	return x
}

func TestWP04DestructiveGuard(t *testing.T) {
	// Validation must happen before using the connection; nil proves no SQL is issued.
	for _, target := range []string{"vikunjatest", "wp04_shared", "wp04_0123456789abcdef0123456789abcdef;evil"} {
		require.Error(t, dropWP04Database(nil, target, "vikunjatest"))
	}
	name := "wp04_0123456789abcdef0123456789abcdef"
	require.Error(t, dropWP04Database(nil, name, name))
}

func TestWP04NoUnguardedDestructiveSQL(t *testing.T) {
	destructive := wp04DestructiveSQL
	for _, file := range []string{"rrule_upgrade_histories_test.go", "rrule_upgrade_histories_fixtures_test.go", "rrule_upgrade_histories_isolation_test.go"} {
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		require.NoError(t, err)
		for _, declaration := range tree.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Name.Name == "dropWP04Database" || fn.Name.Name == "BeforeProcess" || fn.Name.Name == "TestWP04AdminGuardRejectsDestructiveStatements" {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				expr, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				if value, ok := wp04ConstantString(expr); ok {
					require.NotRegexp(t, destructive, value, "%s contains destructive SQL outside the guard", file)
					return false
				}
				return true
			})
		}

	}
	for key := range fixtureBlobs {
		parts := strings.Split(key, "/")
		require.Len(t, parts, 2)
		history := historyU
		if parts[1] == "R7" {
			history = historyRRule7
		}
		statements, _, _ := decodeFixture(t, parts[0], history)
		for _, statement := range statements {
			require.NotRegexp(t, destructive, statement, "fixture %s", key)
		}
	}
}

// wp04ConstantString also detects SQL assembled from adjacent string constants.
func wp04ConstantString(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(e.Value)
		return value, err == nil
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := wp04ConstantString(e.X)
		if !ok {
			return "", false
		}
		right, ok := wp04ConstantString(e.Y)
		return left + right, ok
	case *ast.ParenExpr:
		return wp04ConstantString(e.X)
	}
	return "", false
}

func TestWP04TargetDSNRemovesDatabaseOverrides(t *testing.T) {
	name := "wp04_0123456789abcdef0123456789abcdef"
	query := "sslmode=disable&default_transaction_isolation=read%20committed&search_path=%22a+b%2Bc%22&repeat=one&repeat=two"
	got, err := wp04TargetDSN(schemas.POSTGRES, "postgres://user:pass@localhost/shared?dbname=shared&data%62ase=shared&"+query, name)
	require.NoError(t, err)
	u, err := url.Parse(got)
	require.NoError(t, err)
	require.Equal(t, "/"+name, u.Path)
	require.Equal(t, query, u.RawQuery)
	require.Empty(t, u.Query().Get("dbname"))
	require.Empty(t, u.Query().Get("database"))
	require.Equal(t, "disable", u.Query().Get("sslmode"))
	mysqlQuery := "parseTime=true&custom=read%20committed&other=a+b%2Bc"
	got, err = wp04TargetDSN(schemas.MYSQL, "user:pass@tcp(localhost:3306)/shared?dbname=shared&data%62ase=shared&"+mysqlQuery, name)
	require.NoError(t, err)
	require.Equal(t, "user:pass@tcp(localhost:3306)/"+name+"?"+mysqlQuery, got)
	for _, credentials := range []string{"u:p?q", "u:p/@?q"} {
		t.Run(credentials, func(t *testing.T) {
			prefix := credentials + "@tcp(localhost:3306)/"
			got, err := wp04TargetDSN(schemas.MYSQL, prefix+"shared?dbname=shared&data%62ase=shared&"+mysqlQuery, name)
			require.NoError(t, err)
			require.Equal(t, prefix+name+"?"+mysqlQuery, got)
			cfg, err := mysql.ParseDSN(got)
			require.NoError(t, err)
			require.Equal(t, name, cfg.DBName)
		})
	}
	cfg, err := mysql.ParseDSN(got)
	require.NoError(t, err)
	require.Equal(t, name, cfg.DBName)
	require.NotContains(t, cfg.Params, "dbname")
	require.NotContains(t, cfg.Params, "database")
}

func TestWP04AdminGuardRejectsDestructiveStatements(t *testing.T) {
	x, err := xorm.NewEngine("sqlite3", "file:vikunjatest?mode=memory&cache=shared")
	require.NoError(t, err)
	defer x.Close()
	_, err = x.Exec("CREATE TABLE stand_in (id INTEGER)")
	require.NoError(t, err)
	name := "wp04_0123456789abcdef0123456789abcdef"
	x.AddHook(&wp04AdminGuard{name: name, quoted: x.Quote(name)})
	for _, statement := range []string{"DROP SCHEMA public CASCADE", "DROP TABLE stand_in", "TRUNCATE stand_in"} {
		_, err = x.Exec(statement)
		require.ErrorContains(t, err, "WP04 admin guard rejected")
	}
	type standIn struct{ ID int }
	err = x.DropTables(&standIn{})
	require.ErrorContains(t, err, "WP04 admin guard rejected")
}

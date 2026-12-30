package storagecompact

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"
)

type compactConnector struct {
	queries        *[]string
	optimizeStatus string
}

func (c compactConnector) Connect(context.Context) (driver.Conn, error) { return compactConn{c}, nil }
func (c compactConnector) Driver() driver.Driver                        { return compactDriver{c} }

type compactDriver struct{ c compactConnector }

func (d compactDriver) Open(string) (driver.Conn, error) { return compactConn{d.c}, nil }

type compactConn struct{ c compactConnector }

func (c compactConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("unexpected prepare")
}
func (c compactConn) Close() error              { return nil }
func (c compactConn) Begin() (driver.Tx, error) { return nil, fmt.Errorf("unexpected transaction") }
func (c compactConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	*c.c.queries = append(*c.c.queries, q)
	switch {
	case q == "SELECT DATABASE()":
		return &compactRows{values: [][]driver.Value{{"testdb"}}}, nil
	case strings.Contains(q, "information_schema.TABLES"):
		return &compactRows{values: [][]driver.Value{{int64(1), int64(16), int64(8)}}}, nil
	case strings.HasPrefix(q, "OPTIMIZE TABLE"):
		kind := "status"
		if c.c.optimizeStatus != "OK" {
			kind = "error"
		}
		return &compactRows{values: [][]driver.Value{{"testdb.table", "optimize", kind, c.c.optimizeStatus}}}, nil
	}
	return nil, fmt.Errorf("unexpected query %s", q)
}

type compactRows struct {
	values [][]driver.Value
	pos    int
}

func (r *compactRows) Columns() []string {
	n := 1
	if len(r.values) > 0 {
		n = len(r.values[0])
	}
	cols := make([]string, n)
	for i := range cols {
		cols[i] = fmt.Sprint(i)
	}
	return cols
}
func (r *compactRows) Close() error { return nil }
func (r *compactRows) Next(dest []driver.Value) error {
	if r.pos == len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.pos])
	r.pos++
	return nil
}

func TestRunDryRunAndOptimizeStatus(t *testing.T) {
	for _, tc := range []struct {
		name         string
		apply        bool
		status       string
		wantError    bool
		wantOptimize int
	}{
		{"dry-run", false, "OK", false, 0},
		{"apply", true, "OK", false, 2},
		{"server-error", true, "table is corrupt", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			db := sql.OpenDB(compactConnector{&queries, tc.status})
			defer db.Close()
			o := Options{Apply: tc.apply, BackupID: "test-backup", ExpectedDatabase: "testdb", DataDir: t.TempDir(), AllowEnv: "true"}
			var reports []TableReport
			err := Run(t.Context(), db, o, func(r TableReport) error { reports = append(reports, r); return nil })
			if (err != nil) != tc.wantError {
				t.Fatalf("err=%v", err)
			}
			optimized := 0
			for _, q := range queries {
				if strings.HasPrefix(q, "OPTIMIZE TABLE") {
					optimized++
				}
			}
			if optimized != tc.wantOptimize {
				t.Fatalf("optimized %d tables", optimized)
			}
			if !tc.wantError && len(reports) != 2 {
				t.Fatalf("reports=%v", reports)
			}
		})
	}
}

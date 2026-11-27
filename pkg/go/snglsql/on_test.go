package snglsql_test

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"duckfam.us/sngl/pkg/go/snglsql"
)

func TestAStatementRunsOnTheConnectionItIsHanded(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, done BOOLEAN)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	n, last, f := snglsql.ExecOn(ctx, db, "INSERT INTO t (done) VALUES (?)", "[true]", nil)
	if f != nil || n != 1 || last != 1 {
		t.Fatalf("exec: %d, %d, %+v", n, last, f)
	}
	rows, f := snglsql.QueryOn(ctx, db, "SELECT id, done FROM t", "", nil, []string{"id", "done"}, []string{"", "bool"})
	if f != nil || rows != `[{"id":1,"done":true}]` {
		t.Fatalf("query: %s, %+v", rows, f)
	}
	if _, f := snglsql.QueryOn(ctx, db, "SELECT * FROM missing", "", nil, nil, nil); f == nil || f.Message == "" {
		t.Fatalf("a failing query: %+v", f)
	}
}

package sngl_test

// The fixtures' sql.query runs on the interpreter, which links no driver of
// its own (cmd/sngl/sql_drivers.go).
import (
	_ "duckfam.us/sngl/pkg/go/snglsql/mysql"
	_ "duckfam.us/sngl/pkg/go/snglsql/postgresql"
	_ "duckfam.us/sngl/pkg/go/snglsql/sqlite"
)

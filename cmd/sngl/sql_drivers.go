package main

// The interpreter runs a program's sql.query against whichever engine it
// names, through the driver that engine's package registers. The drivers are
// linked here, by the binary that runs programs, rather than by
// internal/interp: every test binary that links the interpreter would
// otherwise compile and link SQLite, pgx and the MySQL driver.
import (
	_ "duckfam.us/sngl/pkg/go/snglsql/mysql"
	_ "duckfam.us/sngl/pkg/go/snglsql/postgresql"
	_ "duckfam.us/sngl/pkg/go/snglsql/sqlite"
)

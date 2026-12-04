package codemodel

import (
	"database/sql"
	"strings"
	"testing"
)

func TestSQLFingerprintsAgreeWithSQLiteObservations(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, observe string
		equivalent                   bool
	}{
		{
			name:    "default string spaces and doubled quote",
			before:  "CREATE TABLE item (v TEXT DEFAULT 'two  '' spaces');",
			after:   "CREATE TABLE item (v TEXT DEFAULT 'two '' spaces');",
			observe: "SELECT dflt_value FROM pragma_table_info('item')",
		},
		{
			name:    "table metadata preserves type layout",
			before:  "CREATE TABLE item (v DOUBLE  PRECISION);",
			after:   "CREATE TABLE item (v DOUBLE PRECISION);",
			observe: "SELECT type FROM pragma_table_info('item')",
		},
		{
			name:    "table metadata preserves default expression layout",
			before:  "CREATE TABLE item (v INTEGER DEFAULT (1 + 2));",
			after:   "CREATE TABLE item (v INTEGER DEFAULT (1+2));",
			observe: "SELECT dflt_value FROM pragma_table_info('item')",
		},
		{
			name:    "carriage return in string",
			before:  "CREATE VIEW item AS SELECT 'first\r\nsecond' AS v;",
			after:   "CREATE VIEW item AS SELECT 'first\nsecond' AS v;",
			observe: "SELECT hex(v) FROM item",
		},
		{
			name:    "column identifier whitespace",
			before:  `CREATE TABLE item ("a  b" INTEGER);`,
			after:   `CREATE TABLE item ("a b" INTEGER);`,
			observe: "SELECT name FROM pragma_table_info('item')",
		},
		{
			name:    "implicitly named result column",
			before:  "CREATE VIEW item AS SELECT 1+1;",
			after:   "CREATE VIEW item AS SELECT 1 + 1;",
			observe: "SELECT name FROM pragma_table_info('item')",
		},
		{
			name:       "explicit result name with external whitespace",
			before:     "CREATE VIEW item AS SELECT 'first\r\nsecond' AS v;",
			after:      "CREATE\r\n VIEW item\r\nAS SELECT\r\n 'first\r\nsecond'\r\n AS v ;",
			observe:    "SELECT hex(v) FROM item",
			equivalent: true,
		},
		{
			name:       "DDL token layout and comments",
			before:     `CREATE TABLE item ("a  b" INTEGER);`,
			after:      "CREATE\nTABLE /* layout */ item(\n\"a  b\"\tINTEGER\n) ;",
			observe:    "SELECT name FROM pragma_table_info('item')",
			equivalent: true,
		},
		{
			name:    "numeric token type",
			before:  "CREATE VIEW item AS SELECT 1. AS v;",
			after:   "CREATE VIEW item AS SELECT 1 AS v;",
			observe: "SELECT typeof(v) FROM item",
		},
		{
			name:    "blob versus text",
			before:  "CREATE VIEW item AS SELECT X'3132' AS v;",
			after:   "CREATE VIEW item AS SELECT '3132' AS v;",
			observe: "SELECT typeof(v) || ':' || hex(v) FROM item",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observe := func(source string) (string, string, string) {
				t.Helper()
				// Only the fixed fixtures above execute, on separate databases.
				db, err := sql.Open("sqlite3", ":memory:")
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				db.SetMaxOpenConns(1)
				if _, err := db.ExecContext(t.Context(), source); err != nil {
					t.Fatal(err)
				}
				var result string
				if err := db.QueryRowContext(t.Context(), tc.observe).Scan(&result); err != nil {
					t.Fatal(err)
				}
				f, ok := ParseRootForStructure("schema.sql", "", "", source)
				if !ok || len(f.Elements) != 1 {
					t.Fatalf("missing supported declaration: %+v", f)
				}
				file := f.StructureFingerprint(nil)
				if direct := Fingerprint(LangSQL, source); direct != file || !strings.HasPrefix(file, SQLFingerprintV1Prefix) {
					t.Fatalf("direct/structure file fingerprints disagree: %q, %q", direct, file)
				}
				decl := f.StructureFingerprint(&f.Elements[0])
				return result, file, decl
			}
			before, beforeFile, beforeDecl := observe(tc.before)
			after, afterFile, afterDecl := observe(tc.after)
			if (before == after) != tc.equivalent {
				t.Fatalf("SQLite results %q and %q, equivalent = %v", before, after, tc.equivalent)
			}
			if (beforeFile == afterFile) != tc.equivalent || (beforeDecl == afterDecl) != tc.equivalent {
				t.Fatalf("SQLite results %q / %q; file fingerprints %s / %s, declaration fingerprints %s / %s", before, after, beforeFile, afterFile, beforeDecl, afterDecl)
			}
		})
	}
}

func TestSQLFingerprintLexicalBoundaries(t *testing.T) {
	for _, pair := range [][2]string{
		{"CREATE VIEW v AS SELECT x'3132' AS q;", "CREATE VIEW v AS SELECT x '3132' AS q;"},
		{"CREATE VIEW v AS SELECT 1.2 AS q;", "CREATE VIEW v AS SELECT 1 .2 AS q;"},
		{"CREATE VIEW v AS SELECT 'a''b' AS q;", "CREATE VIEW v AS SELECT 'a' 'b' AS q;"},
		{"CREATE VIEW v AS SELECT 3--2\n AS q;", "CREATE VIEW v AS SELECT 3- -2\n AS q;"},
	} {
		if Fingerprint(LangSQL, pair[0]) == Fingerprint(LangSQL, pair[1]) {
			t.Errorf("different tokens share a fingerprint: %q / %q", pair[0], pair[1])
		}
	}
}

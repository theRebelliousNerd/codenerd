package codemodel

import (
	"database/sql"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestSQLDeclarationsMatchSQLiteCatalog(t *testing.T) {
	const table = `CREATE TABLE main."a.b" (id INTEGER PRIMARY KEY);`
	const view = `CREATE VIEW main."view.x" AS SELECT id FROM "a.b";`
	const index = `CREATE UNIQUE INDEX "index.x" ON "a.b" (id);`
	// Execute only this fixed common SQL fixture in a private in-memory
	// database. The declaration parser itself never opens SQLite.
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	source := "-- lead café\r\n" + table + "\r\n" + view + "\r\n" + index
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, source); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT name, type, tbl_name FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type catalogObject struct{ kind, relation string }
	catalog := make(map[string]catalogObject)
	for rows.Next() {
		var name string
		var object catalogObject
		if err := rows.Scan(&name, &object.kind, &object.relation); err != nil {
			t.Fatal(err)
		}
		catalog[name] = object
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	file, ok := Parse("schema.SQL", source)
	if !ok || !file.Parsed || len(catalog) != 3 || len(file.Elements) != len(catalog) {
		t.Fatalf("model = %+v, catalog = %v", file, catalog)
	}
	for i, expected := range []struct{ key, owner, source string }{
		{`main."a.b"`, "main", table},
		{`main."view.x"`, "main", view},
		{`"a.b"."index.x"`, `"a.b"`, index},
	} {
		e := file.Element(expected.key)
		if e == nil || e.Receiver != expected.owner || e.StartLine != i+2 ||
			file.Source[e.Start:e.End] != expected.source || file.Source[e.NameStart:e.NameEnd] != e.Name ||
			e.Revision != Revision(expected.source) || catalog[strings.Trim(e.Name, `"`)].kind != string(e.Kind) {
			t.Fatalf("%s: %#v", expected.key, e)
		}
		if e.Kind == KindSQLIndex && catalog[strings.Trim(e.Name, `"`)].relation != strings.Trim(e.Receiver, `"`) {
			t.Fatalf("index target mismatch: %#v", e)
		}
	}
}

func TestSQLDeclarationIdentityAndNonExecution(t *testing.T) {
	source := "CREATE\r\n TABLE /* inner */ \"s.dot\" /* separator */ . \"item#1\" (id INTEGER);\r" +
		"CREATE TABLE \"s.dot\".\"item#1\" (id INTEGER);\r\n" +
		"CREATE TABLE \"s.dot.item#1\" (id INTEGER);\r\n" +
		"SELECT 'CREATE TABLE hidden_literal (z int);' FROM reference_name;\r\n" +
		"INSERT INTO remote_name VALUES ('CREATE VIEW hidden_dynamic AS SELECT 1');\r\n" +
		"-- CREATE TABLE hidden_comment (z int);\r\n" +
		"CREATE TABLE stable (z INTEGER)"
	f, ok := ParseRoot("schema.sql", "", "", source)
	if !ok || !f.Parsed || len(f.Elements) != 4 {
		t.Fatalf("unexpected model: %+v", f)
	}
	const qualified = `"s.dot"."item#1"`
	matches := f.Lookup(qualified)
	if len(matches) != 2 || matches[0].Key != qualified+"#1" || matches[1].Key != qualified+"#2" {
		t.Fatalf("duplicate lookup: %+v", matches)
	}
	const declaration = "CREATE\n TABLE /* inner */ \"s.dot\" /* separator */ . \"item#1\" (id INTEGER);"
	first := matches[0]
	if f.Source != Normalize(source) || f.Source[first.Start:first.End] != declaration ||
		f.Source[first.NameStart:first.NameEnd] != `"item#1"` ||
		first.DeclLine != 1 || first.EndLine != 2 || first.Revision != Revision(declaration) {
		t.Fatalf("normalized declaration span: %#v", first)
	}
	if f.Element(`"s.dot.item#1"`) == nil || len(f.Lookup("item#1")) != 0 {
		t.Fatalf("quoted name was transformed: %+v", f.Elements)
	}
	if f.Element("stable") == nil {
		t.Fatal("EOF declaration without semicolon missing")
	}
	for _, forbidden := range []string{"hidden_literal", "reference_name", "remote_name", "hidden_dynamic", "hidden_comment", "id"} {
		if len(f.Lookup(forbidden)) > 0 {
			t.Fatalf("non-declaration %s was promoted", forbidden)
		}
	}
}

func TestSQLUnsupportedSyntaxKeepsValidSibling(t *testing.T) {
	f, ok := Parse("schema.sql", "CREATE TABLE before_bad (v INTEGER);\n"+
		"CREATE TABLE [bracket] (v INTEGER);\n"+
		"CREATE INDEX main.not_supported ON before_bad (v);\n"+
		"CREATE INDEX ON before_bad (v);\n"+
		"CREATE TABLE after_bad (v INTEGER);")
	if !ok || f.Parsed || len(f.Elements) != 2 || len(f.Errors) != 3 {
		t.Fatalf("expected only valid siblings and three diagnostics: %+v", f)
	}
	if f.Element("before_bad") == nil || f.Element("after_bad") == nil {
		t.Fatalf("clean siblings absent: %+v", f.Elements)
	}
}

func TestSQLLargeValidSourcesRemainComplete(t *testing.T) {
	const count = 4100
	const statement = "CREATE TABLE t (v INTEGER);"
	for _, tc := range []struct {
		name   string
		source string
		count  int
		key    string
	}{
		{"byte length beyond the default fast-scan budget", strings.Repeat(" ", (2<<20)+1) + statement, 1, "t"},
		{"many declarations", strings.Repeat(statement+"\n", count), count, "t#4100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := Parse("large.sql", tc.source)
			if !ok || !f.Parsed || len(f.Errors) != 0 || len(f.Elements) != tc.count || f.Element(tc.key) == nil {
				t.Fatalf("large valid input did not produce %d declarations; errors=%v", tc.count, f.Errors)
			}
		})
	}
}

func TestSQLLineCommentsMatchSQLiteAcrossBareCR(t *testing.T) {
	const source = "CREATE TABLE initial (v TEXT DEFAULT '--\rquoted');\r\n" +
		"-- comment\rCREATE TABLE phantom (v INTEGER);\r" +
		"CREATE VIEW hidden AS SELECT 1 AS v;\r\n" +
		"CREATE TABLE real_table (v INTEGER);\r-- comment at EOF\r" +
		"CREATE INDEX phantom_index ON real_table(v);"
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	var names string
	if err := db.QueryRowContext(t.Context(), "SELECT group_concat(name, ',') FROM (SELECT name FROM sqlite_schema ORDER BY name)").Scan(&names); err != nil {
		t.Fatal(err)
	}
	f, ok := ParseRootForStructure("schema.sql", "", "", source)
	if !ok || !f.Parsed || f.Source != Normalize(source) || len(f.Elements) != 2 {
		t.Fatalf("SQLite catalog %s, model %+v", names, f)
	}
	if want := f.Elements[0].Name + "," + f.Elements[1].Name; names != want {
		t.Fatalf("SQLite catalog %q differs from model %q", names, want)
	}
	if e := f.Element("real_table"); e == nil || e.StartLine != 6 || f.Text(e) != "CREATE TABLE real_table (v INTEGER);" {
		t.Fatalf("display line and span changed: %+v", e)
	}
	reformatted := strings.Replace(source, "CREATE TABLE phantom", "CREATE TABLE phantom_with_other_name", 1)
	if Fingerprint(LangSQL, source) != Fingerprint(LangSQL, reformatted) {
		t.Fatal("changing hidden comment text changed the structural source fingerprint")
	}
}

func TestSQLDiagnosticsAfterBareCRLineCommentUseDisplayCoordinates(t *testing.T) {
	const source = "-- hidden\rCREATE TABLE phantom (v INTEGER);\r\nCREATE TABLE [unsupported] (v INTEGER);"
	f, ok := Parse("schema.sql", source)
	if !ok || f.Parsed || len(f.Elements) != 0 || len(f.Errors) != 1 || f.Errors[0].Line != 3 {
		t.Fatalf("diagnostic does not use display coordinates: %+v", f)
	}
}

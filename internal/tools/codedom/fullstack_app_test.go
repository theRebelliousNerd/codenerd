package codedom_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The ordinary test uses the registry and the production world index. Set
// CODENERD_FULLSTACK_ORACLE=1 with tsc, Node 24+, react and react-dom available
// to also compile the JSX and run the application on loopback.
func TestFullStackEditsThroughRegisteredTools(t *testing.T) {
	const view = "web/Inventory.tsx"
	const server = "api/inventory.cjs"
	const schema = "db/schema.sql"
	const ui = `declare function require(name: string): any;
const React = require("react");
export function Inventory(props: { label: string }) {
  return <h1>{props.label}</h1>;
}
`
	const handler = `function listInventory(db) {
  const item = db.prepare("SELECT name FROM inventory").get();
  return { label: item.name };
}
module.exports = { listInventory };
`
	const migration = "CREATE TABLE inventory(name TEXT NOT NULL);\nINSERT INTO inventory VALUES ('pear');\n"
	reg, root := structWorkspace(t, map[string]string{view: ui, server: handler, schema: migration})
	readSource := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, symbol := range []struct{ path, name, ref string }{
		{view, "Inventory", "web.Inventory"},
		{server, "listInventory", "api.listInventory"},
		{schema, "inventory", schema + ":inventory"},
	} {
		path, name := symbol.path, symbol.name
		out := run(t, reg, "find_symbol", map[string]any{"path": path, "name": name})
		if !strings.Contains(out, "  "+symbol.ref+"  rev ") {
			t.Fatalf("missing %s in %s: %s", name, path, out)
		}
	}
	fullStackRuntime(t, root, "<h1>pear</h1>")
	edit := func(path, ref, before, after string) {
		t.Helper()
		src := run(t, reg, "get_element", map[string]any{"path": path, "ref": ref})
		match := regexp.MustCompile(`rev ([a-f0-9]{12})`).FindStringSubmatch(src)
		if len(match) != 2 {
			t.Fatalf("%s missing revision: %s", ref, src)
		}
		args := map[string]any{"path": path, "ref": ref, "revision": match[1], "old": before, "new": after}
		run(t, reg, "edit_element", args)
		if current := run(t, reg, "get_element", map[string]any{"path": path, "ref": ref}); !strings.Contains(current, after) {
			t.Fatalf("%s did not reflect the edit: %s", ref, current)
		}
		// Make a different edit using the old revision, isolating the stale
		// precondition from an idempotent retry or an unmatched text anchor.
		args["old"], args["new"] = after, before
		if _, err := reg.Execute(t.Context(), "edit_element", args); err == nil || !strings.Contains(err.Error(), "precondition") {
			t.Fatalf("stale revision for %s returned %v", ref, err)
		}
	}
	edit(server, "listInventory", "label: item.name", "label: item.name.toUpperCase()")
	edit(view, "Inventory", "<h1>{props.label}</h1>", "<strong>{props.label}</strong>")
	if readSource(schema) != migration {
		t.Fatal("schema changed during application edits")
	}
	fullStackRuntime(t, root, "<strong>PEAR</strong>")
}

func fullStackRuntime(t *testing.T, root, want string) {
	t.Helper()
	if os.Getenv("CODENERD_FULLSTACK_ORACLE") != "1" {
		return
	}
	build := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "tsc", "--target", "es2022", "--module", "commonjs", "--jsx", "react", "--outDir", build, "web/Inventory.tsx")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile TSX: %v\n%s", err, out)
	}
	const exercise = `
const { DatabaseSync } = require("node:sqlite");
const { createServer } = require("node:http");
const { readFileSync } = require("node:fs");
const React = require("react");
const { renderToStaticMarkup } = require("react-dom/server");
const { Inventory } = require(process.argv[1]);
const { listInventory } = require("./api/inventory.cjs");
async function run() {
  const db = new DatabaseSync(":memory:");
  db.exec(readFileSync("./db/schema.sql", "utf8"));
  const server = createServer((req, res) => {
    if (req.url !== "/inventory") { res.writeHead(404).end(); return; }
    res.setHeader("content-type", "application/json");
    res.end(JSON.stringify(listInventory(db)));
  });
  try {
    await new Promise((resolve,reject) => server.once("error", reject).listen(0, "127.0.0.1", resolve));
    const res = await fetch("http://127.0.0.1:" + server.address().port + "/inventory");
    if (!res.ok) throw new Error("HTTP " + res.status);
    console.log(renderToStaticMarkup(React.createElement(Inventory, await res.json())));
  } finally {
    server.close();
    db.close();
  }
}
run().catch(err => { console.error(err); process.exitCode = 1; });
`
	cmd = exec.CommandContext(t.Context(), "node", "--disable-warning=ExperimentalWarning", "-e", exercise, filepath.Join(build, "Inventory.js"))
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("run application: %v\n%s\nwant %s", err, out, want)
	}
	t.Logf("rendered %s from the SQLite-backed HTTP endpoint", want)
}

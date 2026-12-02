package codemodel

import (
	"strings"
	"testing"
)

func TestPHPDeclarationModelUsesWrittenNamespaces(t *testing.T) {
	const src = `<!doctype html>
<?php
namespace App\Api;
use Other\Imported as Alias;
const A = 1, B = 2;
#[Note]
final class Demo extends Alias {
    public const YES = 1, NO = 0;
    private const SECRET = 2;
    protected function hidden(): string { return "café"; }
    function publicMethod() {}
    use Tool;
}
interface Contract { public function run(); }
trait Tool { private function run() {} }
enum Flavor: string {
    case Sweet = 'sweet';
    public function run() {}
}
function top() { function local_only() {} }
namespace Other;
function sibling() {}
?>
<p>Unrelated</p>
`
	f, ok := Parse("index.php", src)
	if !ok || f == nil || !f.Parsed {
		t.Fatalf("PHP did not parse: %+v", f)
	}
	for _, want := range []struct {
		key, name, owner, text string
		kind                   Kind
		public                 bool
	}{
		{"App.Api", "App\\Api", "", "namespace App\\Api;", KindNamespace, true},
		{"App.Api.A", "A", "App.Api", "A = 1", KindConst, true},
		{"App.Api.B", "B", "App.Api", "B = 2", KindConst, true},
		{"App.Api.Demo", "Demo", "App.Api", "final class Demo extends Alias", KindClass, true},
		{"App.Api.Demo.YES", "YES", "App.Api.Demo", "YES = 1", KindConst, true},
		{"App.Api.Demo.NO", "NO", "App.Api.Demo", "NO = 0", KindConst, true},
		{"App.Api.Demo.SECRET", "SECRET", "App.Api.Demo", "private const SECRET = 2;", KindConst, false},
		{"App.Api.Demo.hidden", "hidden", "App.Api.Demo", "protected function hidden(): string { return \"café\"; }", KindMethod, false},
		{"App.Api.Demo.publicMethod", "publicMethod", "App.Api.Demo", "function publicMethod() {}", KindMethod, true},
		{"App.Api.Contract", "Contract", "App.Api", "interface Contract", KindInterface, true},
		{"App.Api.Contract.run", "run", "App.Api.Contract", "public function run();", KindMethod, true},
		{"App.Api.Tool", "Tool", "App.Api", "trait Tool", KindTrait, true},
		{"App.Api.Tool.run", "run", "App.Api.Tool", "private function run() {}", KindMethod, false},
		{"App.Api.Flavor", "Flavor", "App.Api", "enum Flavor: string", KindEnum, true},
		{"App.Api.Flavor.Sweet", "Sweet", "App.Api.Flavor", "case Sweet = 'sweet';", KindVariant, true},
		{"App.Api.Flavor.run", "run", "App.Api.Flavor", "public function run() {}", KindMethod, true},
		{"App.Api.top", "top", "App.Api", "function top()", KindFunction, true},
		{"Other.sibling", "sibling", "Other", "function sibling() {}", KindFunction, true},
	} {
		e := elem(t, f, want.key)
		if e.Name != want.name || e.Receiver != want.owner || e.Kind != want.kind || e.Exported != want.public {
			t.Errorf("key %s: got %+v", want.key, e)
		}
		if got := f.Text(e); !strings.Contains(got, want.text) {
			t.Errorf("key %s: source %q missing %q", want.key, got, want.text)
		}
		if got := f.Source[e.NameStart:e.NameEnd]; got != want.name {
			t.Errorf("key %s: name bytes %q, want %q", want.key, got, want.name)
		}
	}
	for _, e := range f.Elements {
		if e.Name == "Alias" || e.Name == "Imported" || e.Name == "local_only" {
			t.Errorf("invented declaration: %+v", e)
		}
	}
}

func TestPHPBracedNamespacesAreIndependentScopes(t *testing.T) {
	const src = `<?php
namespace App\Api { function a() {} }
namespace { function global_fn() {} }
namespace Demo { function a() {} }
`
	f, ok := Parse("index.PHP", src)
	if !ok || f == nil || !f.Parsed {
		t.Fatalf("PHP did not parse: %+v", f)
	}
	for key, owner := range map[string]string{"App.Api.a": "App.Api", "global_fn": "", "Demo.a": "Demo"} {
		if e := elem(t, f, key); e.Receiver != owner || e.Kind != KindFunction {
			t.Errorf("wrong scope for %s: %+v", key, e)
		}
	}
	if len(f.Elements) != 5 {
		t.Fatalf("anonymous namespace must not receive a declaration: %+v", f.Elements)
	}
}

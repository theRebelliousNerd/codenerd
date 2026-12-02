//go:build cgo

package gates

import "testing"

func TestParsedTestDeclarations(t *testing.T) {
	for _, tc := range []struct {
		path, source string
		want         int
	}{
		{"tests/test_data.py", `
"""
def test_docstring(): pass
"""
# def test_comment(): pass
@pytest.mark.parametrize("value", [1, 2])
def test_decorated(value): pass
async def test_async(): pass
def helper():
    def test_nested(): pass
class Helper:
    def test_uncollected_class(self): pass
class TestOrdinary:
    def test_body(self): pass
    @staticmethod
    def test_static(): pass
`, 4},
		{"web/source.tsx", "test('outside naming convention', () => <div />)", 0},
		{"web/__tests__/view.tsx", `
/*
test("comment", () => {})
*/
const example = ` + "`\ntest('example', () => {})\n`" + `
const render = () => <div />;
describe("component", () => {
    test('base', render); it./* selection */ only("focused", render)
    test.concurrent.skip("skipped", render)
    test./* factory */ each(rows.map(x => [x]))("parameterized", render)
    it.only.each([1, 2])("focused table", render)
    test.each` + "`column\n${1}`" + `("tagged table", render)
    test.each(["unused table"])
    helper.test("other object", render)
});
`, 6},
		{"web/app.spec.mts", `it(/* title */ "uses comments", async () => {})`, 1},
		{"src/lib.rs", `
const EXAMPLE: &str = r#"
#[test]
fn example() {}
"#;
/*
#[test]
fn comment() {}
*/
#[test]
#[ignore]
fn top_level() {}
#[test]
const NOT_A_TEST: u8 = 0;
fn still_not_a_test() {}
mod tests {
    #[tokio /* runtime */ :: test(flavor = "current_thread")]
    // Attribute belongs to the next item.
    async fn nested() {}
    mod deeper {
        #[/* before */ test /* after */] fn inline_attr() {}
    }
}
`, 3},
	} {
		t.Run(tc.path, func(t *testing.T) {
			got, err := testsIn(tc.path, []byte(tc.source))
			if got != tc.want || err != nil {
				t.Fatalf("testsIn = %d, %v; want %d tests", got, err, tc.want)
			}
		})
	}
}

func TestCountTestsUnavailableOnNonGoSyntaxErrors(t *testing.T) {
	for _, tc := range []struct{ path, source string }{
		{"tests/test_data.py", "def test_valid(): pass\ndef test_invalid(\n"},
		{"tests/app.spec.ts", "test('valid', () => {})\nconst value = ;\n"},
		{"src/lib.rs", "#[test] fn valid() {}\nfn invalid(\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{tc.path: tc.source})
			if got, err := CountTests(root); got != 0 || err == nil {
				t.Fatalf("CountTests = %d, %v; want unavailable", got, err)
			}
		})
	}
}

func TestCountTests_EachToolchainsConvention(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"store/store.go":           "package store\n\nfunc TestNotATest() {}\n",
		"store/store_test.go":      "package store\n\nfunc TestGet(t *testing.T) {}\nfunc TestMain(m *testing.M) {}\nfunc FuzzParse(f *testing.F) {}\nfunc helper() {}\n",
		"shop/test_cart.py":        "def test_total():\n    pass\n\nclass TestCart:\n    def test_empty(self):\n        pass\n    async def test_async(self):\n        pass\n",
		"shop/cart.py":             "def test_like_name():\n    pass\n",
		"web/app.test.ts":          "test('renders', () => {})\nit(\"works\", () => {})\ntest.each([1,2])('n %d', (n) => {})\n",
		"web/app.ts":               "test('not in a test file', () => {})\n",
		"crate/src/lib.rs":         "#[test]\nfn a() {}\n#[tokio::test]\nasync fn b() {}\n",
		"testdata/x_test.go":       "package x\n\nfunc TestFixture(t *testing.T) {}\n",
		"node_modules/m/a.test.js": "test('dep', () => {})\n",
	})
	got, err := CountTests(root)
	if err != nil {
		t.Fatal(err)
	}
	// go 2 (Get, Fuzz; not TestMain, not the non-test file), python 3,
	// ts 3, rust 2, plus the testdata fixture (a member unless ignored).
	// node_modules stays out via the default ignore list.
	if got != 11 {
		t.Fatalf("CountTests = %d, want 11", got)
	}
}

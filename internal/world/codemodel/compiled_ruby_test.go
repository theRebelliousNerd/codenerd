package codemodel

import (
	"strings"
	"testing"
)

func TestRubyDeclarationsUseWrittenScopes(t *testing.T) {
	const source = `# class Phantom; end
module App::API
  VERSION = "2"
  class Device
    def render? = "café"
    def self.build = new
    class << self
      def render? = true
    end
    def render?(state)
      def generated_here; end
    end
    attr_reader :synthetic
  end
  class ::Rooted
    def foo=(value); end
  end
end
def (App::API::Device).check! = true
`
	file, ok := Parse("runtime.v2/device.rb", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || !file.Parsed || file.Language != LangRuby {
		t.Fatalf("Ruby source did not parse cleanly: %+v", file)
	}
	for _, tc := range []struct {
		key, name, snippet string
		kind               Kind
	}{
		{"App.API", "API", "module App::API", KindNamespace},
		{"App.API.VERSION", "VERSION", `VERSION = "2"`, KindConst},
		{"App.API.Device", "Device", "class Device", KindClass},
		{"App.API.Device.render?#1", "render?", `def render? = "café"`, KindMethod},
		{"App.API.Device.render?#2", "render?", "def render?(state)", KindMethod},
		{"App.API.Device.self.build", "build", "def self.build = new", KindMethod},
		{"App.API.Device.self.render?", "render?", "def render? = true", KindMethod},
		{"Rooted.foo=", "foo=", "def foo=(value); end", KindMethod},
		{"App.API.Device.self.check!", "check!", "def (App::API::Device).check! = true", KindMethod},
	} {
		e := file.Element(tc.key)
		if e == nil || e.Name != tc.name || e.Kind != tc.kind || e.Revision != Revision(file.Text(e)) ||
			file.Source[e.NameStart:e.NameEnd] != tc.name || !strings.Contains(file.Text(e), tc.snippet) {
			t.Errorf("declaration %s = %+v, wanted %q (%v)", tc.key, e, tc.snippet, compiledCKeys(file))
		}
	}
	for _, name := range []string{"Phantom", "generated_here", "synthetic"} {
		if matches := file.Lookup(name); len(matches) != 0 {
			t.Errorf("nondeclaration %s entered outline: %+v", name, matches)
		}
	}
}

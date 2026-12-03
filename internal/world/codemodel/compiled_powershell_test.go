package codemodel

import (
	"os"
	"strings"
	"testing"
)

func TestPowerShellDeclarationsPreserveWrittenTopLevelRanges(t *testing.T) {
	data, err := os.ReadFile("testdata/powershell/Fixture.psm1")
	if err != nil {
		t.Fatal(err)
	}
	// Git may have checked out the fixture with CRLF already.
	source := strings.ReplaceAll(string(data), "\r\n", "\n")
	cases := []struct{ name, signature, span string }{
		{"Get-Café", "function Get-Café([string]$Name)", "function Get-Café([string]$Name) {\n    # braces in strings are not structure\n    \"café }\"\n    function Nested-Fake {}\n}"},
		{"Select-Accent", "filter Select-Accent", "filter Select-Accent {\n    param([string]$Name)\n    $Name\n}"},
		{"script:Get-Scoped", "function script:Get-Scoped", "function script:Get-Scoped {}"},
		{"Empty-Test", "function Empty-Test", "function Empty-Test {}"},
		{"global:Get-Item.Name", "FUNCTION global:Get-Item.Name", "FUNCTION global:Get-Item.Name {}"},
		{"local:Select-Item", "Filter local:Select-Item", "Filter local:Select-Item {}"},
		{"private:José-Name", "function private:José-Name", "function private:José-Name {}"},
	}
	for _, variant := range []struct{ name, input string }{
		{"LF", source},
		{"CRLF", strings.ReplaceAll(source, "\n", "\r\n")},
	} {
		t.Run(variant.name, func(t *testing.T) {
			model, ok := Parse("Fixture.PSM1", variant.input)
			if !ok || model == nil || !model.Parsed || model.Language != "powershell" || model.Source != source {
				t.Fatalf("PowerShell did not parse to its normalized source: %+v", model)
			}
			if len(model.Elements) != len(cases) {
				t.Fatalf("got %d elements, want %d: %+v", len(model.Elements), len(cases), model.Elements)
			}
			for _, tc := range cases {
				e := model.Element(tc.name)
				start := strings.Index(source, tc.span)
				startLine := strings.Count(source[:start], "\n") + 1
				if e == nil || e.Name != tc.name || e.Kind != KindFunction || e.Receiver != "" || e.Exported ||
					e.Start != start || e.End != start+len(tc.span) || model.Text(e) != tc.span ||
					e.StartLine != startLine || e.EndLine != startLine+strings.Count(tc.span, "\n") ||
					model.Source[e.NameStart:e.NameEnd] != tc.name ||
					e.Signature != tc.signature || e.Revision != Revision(tc.span) {
					t.Errorf("wrong source metadata for %s: %+v", tc.name, e)
				}
			}
		})
	}
	if _, ok := Parse("manifest.psd1", source); ok {
		t.Fatal("PowerShell data files must remain outside the declaration model")
	}
}

func TestPowerShellMalformedFunctionKeepsCompleteSiblings(t *testing.T) {
	source, err := os.ReadFile("testdata/powershell/Broken.ps1")
	if err != nil {
		t.Fatal(err)
	}
	model, ok := Parse("Broken.ps1", string(source))
	if !ok || model == nil || model.Parsed || model.Err == nil || len(model.Errors) == 0 {
		t.Fatalf("missing positioned syntax diagnostic: %+v", model)
	}
	if model.Errors[0].Line != 2 || model.Errors[0].Column != 22 ||
		len(model.Elements) != 3 || model.Elements[1].Kind != KindSyntaxError ||
		model.Element("Before-Test") == nil || model.Element("After-Test") == nil || model.Element("Broken-Test") != nil {
		t.Fatalf("incorrect recovery of PowerShell declarations: %+v", model)
	}
}

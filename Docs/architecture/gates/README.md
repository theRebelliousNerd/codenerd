# Gate measurements

A source census measures eligible files within its workspace. A failed read or
directory enumeration makes the measurement unavailable. Overlapping node paths
count each source file once. Test counts need only open files that can contribute
tests. Go counts top-level Test and Fuzz declarations with a runner-compatible
name and signature. Other supported runners use their file and naming conventions.

The captured gate output retains a bounded head and tail. A coverage minimum
requires a complete successful test report with percentages between zero and
one hundred. An empty collection supplies no coverage witness. The Go scope
`./...` includes the root package and its descendants.

GAP-GATES-01 covers the non-Go test census. Count declarations from parsed
source, preserve default test filename conventions, and make the census
unavailable when an eligible file has a syntax error. Count ordinary pytest
module and test-class functions, JavaScript and TypeScript test/it
registrations, and Rust test-attributed functions in crate and inline module
bodies. Parameterized declarations count once. The census does not run the
framework, resolve bindings or custom discovery configuration, expand Rust
macros, or evaluate runtime conditions.

Go-only test censuses and coverage analysis remain available without CGO.
Encountering eligible non-Go source in that build makes the count unavailable.

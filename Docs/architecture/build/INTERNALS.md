# build — internals

Verified 2026-09-20 against commit `456e521` (`main`). All line ranges are
1-indexed file lines in `internal/build/env.go` unless stated.

## The environment pipeline

`GoInvocation` selects the build or test environment for a Go command and
resolves its header-detection root separately from its working directory
(`internal/build/invocation.go:33`). The environment comes from
`GetBuildEnv`, with subcommand-specific defaults from
`GetBuildEnvForTest`. Cross-compilation callers can set their target through
`GetBuildEnvForCompile` (`internal/build/env.go:132`, `:249`, `:306`).

## Flag handling

- `GoInvocation` passes configured flags through `AppendGoFlags` on the
  ordinary build and test path. Explicit flags outrank configured ones.
  Separate value tokens and arguments forwarded to the test binary retain
  their scope (`internal/build/invocation.go:33`;
  `internal/build/env.go:329`).
- `withCountOne` folds a fresh-run default into GOFLAGS when the operator
  supplied no count (`internal/build/env.go:273`).

## Observability and merge helpers

- `SummarizeEnv(env) string` (:355-368) renders an environment for logs,
  redacting secrets via `redactEnvValue` (:371-382) and
  `redactedPlaceholder` (:384-389). Used by the package's own debug logging
  at :163 and :498.
- `MergeEnv(base, additional...) []string` (:601-613) merges env slices,
  later values winning via `setEnvKey` (:588-597); key lookup is
  `hasEnvKey` (:577-585) and value lookup is `envValue` (:392-400).
- `DefaultBuildConfig() *BuildConfig` (:46-49) delegates to
  `config.DefaultBuildConfig`; `BuildConfig` itself (:43) is an alias for
  `config.BuildConfig`, so there is exactly one struct definition. Its only
  production caller is `loadBuildConfig` at :488.
- `GetBuildEnvForModule`'s root walk is the only user of `envSliceFromMap`
  outside config loading (:534-540); both feed through the same merge path.

## Test tags

`TestTagsForWorkspace(workspaceRoot string) []string`
(`internal/build/tags.go:18-23`) returns `-tags sqlite_vec` for codeNERD
workspaces only, detected by `isCodeNERDWorkspace` (`tags.go:25-42`).
The production callers are described in WIRING-AND-NOT-BUILT.md.

## How verified

- Every range above ends at a `func`/`type` line confirmed by the file's
  own element index this turn; bodies were read for `AppendGoFlags`
  (:300-338), `MergeEnv`/`setEnvKey`/`hasEnvKey` (:577-614),
  `GetBuildEnvForTest`'s doc comment (:222-261), and the package comment
  (:1-23).
- Orphan status (no production callers) established by grepping each bare
  function name across the repo: hits are the definition and the package's
  own tests only (`internal/build/env_features_test.go`,
  `internal/build/env_gaps_test.go`).
- The `go`-spawn inventory is owned by
  `TestGoInvocations_WhenSpawningGo_ShouldUseBuildEnvOrBeExempt`
  (`internal/build/go_invocation_inventory_test.go:61`), and the consumer
  list by
  `TestBuildImporters_WhenNewConsumerAppears_ShouldBeDocumented`
  (`go_invocation_inventory_test.go:142`); the exemption map lives at
  :32-52 and the non-test-files scope rule at :26-28.
- Tag behavior is pinned by `TestTestTagsForWorkspace_Detection`
  (`internal/build/tags_test.go:12`).

## Live-test admission remains caller-owned

Workspace command environment filtering does not implicitly forward
`CODENERD_LIVE_TYPESAFE`. Both Go gates and other declared commands retain their
existing allowlists. An owner may explicitly forward the test-only admission
switch through `execution.allowed_env_vars` or the declared command environment.
Unlisted credentials and proxy variables retain their existing behavior. This
is environment selection, not a network sandbox or cross-process usage meter.

`internal/build/live_test_admission_test.go:13` verifies this contract for Go and
non-Go commands. The gate-subprocess controls in
`internal/session/typesafe_live_admission_test.go:89` and
`cmd/nerd/chat/typesafe_live_admission_test.go:89` verify default refusal and
explicit admission through the existing gate runner using in-memory HTTP.

### GAP-BUILD-VERIFICATION-ARGV

Automatic codeNERD gate tags require the exact module leaf and a real
vendored header. Detect the module declaration using Go manifest syntax.
Configured Go flags retain separate value tokens, and explicit invocation
flags take precedence until the argument-forwarding boundary. GOFLAGS test
counts must match actual flag tokens rather than substrings in other values.
Exit: real Go fixtures select the expected test set and distinguish a
lookalike module from the exact module.

Detected include paths containing spaces must reach CGO as a single argument.
A local CGO fixture under a workspace path containing spaces verifies the
header can be found from the ordinary Go invocation.

The default tag is shared by the build gate and the Go environment.
Unrelated ambient flags are retained and do not disable the default tag.
An explicit tag still selects the operator's requested variant.


GAP-BUILD-VERIFICATION-ARGV is implemented. The same exact module and header
test controls gate-tag detection and the default in GOFLAGS
(`internal/build/tags.go:27`; `internal/build/env.go:277`).
`GoInvocation` regression fixtures run a tagged test with its separate
forwarded parameter and compile and run CGO against a header in a workspace
with spaces (`internal/build/verification_argv_test.go:65`, `:96`).

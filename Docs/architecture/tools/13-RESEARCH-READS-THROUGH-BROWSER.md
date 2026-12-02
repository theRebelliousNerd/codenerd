---
doc-class: shipped
subsystem: tools
implementation-status: shipped
last-verified: 2026-10-28
verified-against: b069d3e4
supersedes: []
---

# 13 — Research reads pages through codeNERD's browser

> Written to `Docs/journeys/09-architecture-doc-standard.md` beside this package's July-2026
> files, which are not rewritten yet. Question 2 (what runs) for one capability, written after
> the code (work in flight on 2026-09-29).

## What runs

Steve, 2026-09-29: "instead of fetch for web page pulling or whatever we are using, use the
browser capabilities native to codenerd to scrape data and do research." No research tool reads
a web page with `net/http` any more.

- **One page read.** `readBrowserPage` (`internal/tools/research/browser_read.go`) opens an
  isolated tab, navigates, waits for load and then for DOM stability (the same stable-wait the
  `browser_wait` tool uses), reads the rendered HTML and text, and always closes the tab. A page
  that never goes quiet is an error with no body, never a blank-frame extract. A non-2xx document
  response is reported as `HTTP <code>`.

**GAP-TOOLS-RESEARCH-DOM-QUIET.** Measure an event-query polling window as
of the completed observation pass, including updates published during a
query. The research reader must also confirm that its live DOM observer is
present and the configured DOM-idle interval has elapsed in the browser
when it serializes the page. Asynchronous event delivery can otherwise
make the kernel's observation appear quiet while the browser is changing.
Unconfirmed frames remain pending within the existing timeout. The exit
covers a delayed polling pass, a local changing page and a local page that
settles before capture.

Implemented in `internal/tools/research/browser_reasoning.go:686` and
`internal/tools/research/browser_read.go:247`, `:475`. Regressions cover
updates published during polling and a DOM that changes as the page is read
(`internal/tools/research/browser_reasoning_test.go:240`,
`internal/tools/research/browser_read_test.go:286`).
- **Headless by default.** `research.browser_headless` (`internal/config/research.go:52`, default
  true at `internal/config/research.go:69`) runs research reads in a separate headless Chrome
  (`BrowserRuntime.headlessManager`, `internal/tools/research/browser_runtime.go`), so a read never pops
  a window even when the interactive browser (`browser.headless`) is visible. A missing Chrome is
  an error naming `browser.launch`.
- **The three tools.** `web_fetch` (`internal/tools/research/web_fetch.go:56`) reads through the
  browser, then keeps its HTML-to-markdown conversion and paging. `web_search`
  (`internal/tools/research/web_search.go:47`) drives the DuckDuckGo HTML results page in the
  browser and parses the live DOM. `context7_fetch` (`internal/tools/research/context7.go:43`)
  reads each documentation URL through the browser; the Context7 key is no longer sent to raw
  GitHub, where it was never a credential.
- **No hidden second browser.** `getBrowserManager` (`internal/tools/research/browser.go`) returns
  the manager boot bound with `SetBrowserRuntime`, or nil. Every browser tool refuses at its entry
  with `requireBoundBrowser` when nothing is bound (`TestBrowserToolsRefuseWhenUnbound`).
- **Kernel action.** A kernel `web_search` action's `Target` becomes the query
  (`internal/core/virtual_store_actions.go`; `TestHandleModularTool_WebSearchTargetIsQuery`).

Search discovery on Meta is `grounded_web_search`
(`Docs/architecture/perception/13-META-SEARCH-GROUNDING.md`); the browser then reads the pages
it returns.

## Required contract: Context7 documentation ref continuity

Manifest discovery must carry its requested and observed document/base locator
into linked-document reads. Relative links resolve against that manifest's base,
including its selected repository ref; absolute links preserve their destination
with the existing credential-stripping resolver, except for the equivalent
GitHub raw-file representation specified below. A manifest found on `master`
must never cause a linked guide to be manufactured on `main`.

Common-document fallback uses bounded candidates `main`, then `master`, and selects
one ref for its result. It must not combine different branches as one documentation
snapshot. A manifest that yields no usable documents may proceed to that fallback.
No arbitrary-ref discovery, credential, free-form HTTP client or new browser
manager is introduced. Keep caller cancellation, per-read bounds, owning-host
routing, explicit document caps and no-document errors. Returned source headers
name the actual fetched document. Default-branch documentation is not proof of
compatibility with a workspace's pinned dependency version.

| Gap ID | Deficiency | Target and exit criterion | State |
|---|---|---|---|
| GAP-TOOLS-CONTEXT7-REF | Manifest discovery formerly dropped the successful locator; relative guides and fallback hardcoded `main`. | Browser/local-server tests assert exact locators and selected content for main/master, competing bodies, fallback, redirects, absolute links and Codeberg; acquisition retains correct source content and provenance through the expert compiler. Existing failure/cancellation controls hold. | Implemented; focused browser and compiler integration verification passed. |

`fetchContext7Document` (`internal/tools/research/context7.go:395`) preserves
requested URL, observed document URL, base URI and guarded body. Discovery uses
that base in `parseLlmsTxt` (`:261`); common fallback (`:322`) selects the first
candidate ref with documents. When all manifest candidates are absent, a negative
pass makes three manifest and twelve common-document reads; this is six more
fallback reads than the previous main-only behavior. A discovered manifest may
attempt additional linked reads: the existing `max_docs` cap counts retained
documents, not failed or short linked responses. `context7_ref_test.go:80` verifies
the actual browser requests.
`TestContext7MasterDocumentationReachesProductionExpertPrompt`
(`context7_pipeline_integration_test.go:20`) exercises the registered tool,
acquisition ledger/KB and factory-built expert compiler, with missing-source and
sibling-expert controls. The acquisition adapter retains body and source headers
as separate paragraph atoms; the fixture queries both subject identity and body
terms. This test does not establish automatic provenance pairing for every query.

## Required contract: linked file representation and version claims

A GitHub file-view URL wraps a source file in repository navigation, scripts and
rendered markup. For HTTPS `github.com/owner/repo/blob/ref/file` links to Markdown
or text documentation (`.md`, `.markdown`, `.txt`, `.rst`, `.adoc`), Context7 reads
the equivalent raw file through its existing browser path. Preserve the owner,
repository, escaped ref and complete path. Query-bearing links, explicit
ports, other hosts, URL kinds and file types retain their original destination;
do not guess how to rewrite them. The original manifest link is retained beside
the actual observed raw-document source URL. A raw linked-document read does not
retry the file-view UI or manufacture a different ref. Normal no-document and
common-fallback rules continue to apply to the overall request.

Return the entire selected file, including content beyond the former 8k cut.
This representation choice removes repository UI, not documentation sections.
Keep the explicit 1MB single-document process guard and its cut marker; add no
smaller content cap. The current cut happens after DOM extraction; it does not
establish an earlier browser-allocation or network-byte bound. Caller
cancellation, cleanup, browser ownership and the
working-context archive/recall mechanism retain their existing contracts.

The tool's result explicitly states that compatibility with a requested
dependency version is unverified. Discovery still uses repository branch
candidates and manifest order. `Context7Source` passes a module/topic string;
its fetch callback and the topic cache do not carry the subject's exact version.
No exact-version/ref mapping or relevance-ranking contract is established by
this path. A major suffix in a topic must not be used to invent a repository
branch or claim that a returned migration guide applies to the pinned version.

| Gap ID | Deficiency | Target and exit criterion | State |
|---|---|---|---|
| GAP-TOOLS-CONTEXT7-FILE-VIEW | A Markdown file-view link returned repository HTML rather than the source file. | Preserve full file content and both link/source provenance through real browser reads, registered tool execution, acquisition and expert compilation; retain guards and ref identity. | Implemented; controlled browser and compiler regression tests define the scoped evidence. |
| GAP-TOOLS-CONTEXT7-VERSION-SELECTION | Repository discovery and manifest order do not establish pinned-version relevance. | Define an explicit version/ref input and propagation/cache identity contract, or an explicit applicability judgment; verify mismatched-major and migration-guide controls without inferring branch names. | Open; this file-representation fix does not supply version selection. |

`TestContext7FileViewPayload` serves a controlled repository view and its complete
raw file, measures their byte counts, and checks that tool output contains the
whole file, both locators and the version-compatibility notice, with no repository
UI. `TestContext7LinkedReadURL` checks conservative routing boundaries.
`TestContext7MasterDocumentationReachesProductionExpertPrompt` follows a GitHub
file-view manifest link through the registered tool, KB and factory-built expert
compiler, retaining body and source. These checks do not measure model tokens,
task quality or live-provider cost.

## Browser evidence

`internal/tools/research/browser_read_test.go` drives real Chrome against local servers: static
HTML, a page that inserts its content by script after load, `text/plain` markdown, tab count back
to baseline after each read, and no `net/http` use in the research tools. It ran (Chrome found at
the standard Windows path) on 2026-09-29.

## Not verified / open

- The live DuckDuckGo site was not opened; headless Chrome may receive a challenge page there.
  The parser is proven on a local document with the same markup.
- ~~A custom `browser.launch` does not reach the headless research browser until the factory
  passes it.~~ Closed 2026-10-28: the factory passes `browser.launch`, `browser.reaper`,
  `browser.extra_sensitive_keys`, `browser.max_tabs` and `browser.max_browsers` to
  `research.SetBrowserRuntime`; see "Ownership and retirement" below.

## Ownership and retirement (2026-10-28)

Spec for `Docs/audits/research-browser-ownership-and-evidence-retirement.md`; built.

- **One owner.** `research.BrowserRuntime` (`internal/tools/research/browser_runtime.go`) holds the
  bound interactive manager, the kernel, and the lazily started headless manager. Boot creates it
  (`initAutopoiesisAndBrowser`), `Cortex.Close` closes it before the interactive manager, and boot
  rollback runs `Cortex.Close`. `Close` stops admission, cancels and joins admitted reads, then
  shuts the headless Chrome down; it never touches a replacement runtime's binding.
- **One lease per read.** `readBrowserPage` leases the runtime: manager, kernel and cancellation
  are fixed for the read. The headless manager's sink and retractor are fixed to the runtime's
  kernel (`runtimeKernelSink`); nothing consults the mutable process binding mid-read.
- **Effective configuration.** Research inherits `browser.launch` (binary and flags, minus
  `--user-data-dir` and `--remote-debugging-*`, which are dropped and logged), `browser.reaper`,
  `browser.extra_sensitive_keys`, `browser.max_tabs` and `browser.max_browsers`. Unset
  `browser.launch` falls back to discovery. Research still forces headless, isolated tabs, no
  header ingestion, no bulk evidence recording, no session store, no debugger URL.
- **Evidence retirement.** The DOM sensor publishes `dom_updated` through
  `SessionManager.PublishSessionFacts` (budgeted, sanitized, tracked) and is joined before the tab
  closes. The headless manager has a kernel retractor. Tracked facts are the sanitized spelling the
  sink stored; `browser_epoch` and `browser_stream_saturated` are tracked with their epoch. A saturated
  epoch leaves `SessionFactStats.SaturatedEpochs`. A failed retraction is returned by
  `CloseSession` and queued (`PendingRetirements`) for exact-fact retry.
- **Terminal states.** A sensor that cannot install/publish, or a saturated stream, makes the
  read fail as observation-incomplete. Content read but cleanup failed is
  `browserPage.CleanupErr`; `web_fetch` and `web_search` append a "cleanup pending" notice, and
  Context7 (archived source text) logs it.

## Observation identity (2026-10-28)

- `web_search` reports "No results" only when the page carries DuckDuckGo's own empty-results
  state (a `no-results` class, `duckDuckGoReportsNoResults`); a page with no result cards and no
  such state (a challenge, consent page, changed layout) is an error saying nothing is established.
  The empty answer is scoped: the provider's answer at that time, not proof of absence.
- `readBrowserPage` reads `document.URL` and `document.baseURI` in the same evaluation as the DOM.
  `web_fetch` names the document when the browser ended somewhere other than the requested URL
  (`[document: ... (requested ...)]`) and resolves relative links against `baseURI`; credentials
  are dropped from emitted links.
- A paged `web_fetch` names the snapshot (`sha256:` of the converted document) its window was cut
  from; a continuation passing `snapshot` is refused when the document changed. The unpaged fetch
  archived whole by the working context and paged with `recall_context` remains the way to read
  one retained snapshot without navigating again.
- A research result in the working context (`recordWorkingResult`, any `EffectExternal` tool with
  no file argument) is a non-file observation with a stable revision, not an observation of the
  focus file at that file's digest.

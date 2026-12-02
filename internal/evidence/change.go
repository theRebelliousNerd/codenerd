// Package evidence binds explicit acceptance obligations to workspace contents.
// Its first supported contract is a Go bug fix with pre-existing regression tests.
package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"codenerd/internal/processutil"
	"codenerd/internal/tools"
	"codenerd/internal/workspace"
)

type Obligation struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Package     string `json:"package"`
	Test        string `json:"test"`
	TestFile    string `json:"test_file"`
	Reproducer  bool   `json:"reproducer"`
}

// Contract is supplied by the caller, never extracted from the model's final
// response. The executor copies it before the first tool call.
type Contract struct {
	Task        string       `json:"task"`
	Authority   string       `json:"authority"`
	Obligations []Obligation `json:"obligations"`
}

type Witness struct {
	Obligation            string        `json:"obligation"`
	Snapshot              string        `json:"snapshot"`
	Command               []string      `json:"command"`
	Toolchain             string        `json:"toolchain"`
	ExecutableSHA256      string        `json:"executable_sha256"`
	ExecutableAfterSHA256 string        `json:"executable_after_sha256"`
	Environment           string        `json:"environment_sha256"`
	Status                string        `json:"status"`
	OutputHash            string        `json:"output_sha256"`
	Detail                string        `json:"detail,omitempty"`
	Duration              time.Duration `json:"duration_ns"`
}

type Report struct {
	Contract   Contract  `json:"contract"`
	ContractID string    `json:"contract_sha256"`
	Before     string    `json:"before"`
	After      string    `json:"after"`
	Status     string    `json:"status"`
	Baseline   []Witness `json:"baseline"`
	Witnesses  []Witness `json:"witnesses"`
	Unknown    []string  `json:"unknown,omitempty"`
}

type Transaction struct {
	root             string
	env              []string
	goPath           string
	goExecutableHash string
	contract         Contract
	protected        map[string]string
	report           Report
}

func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func executableIdentity(path string) (string, string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	selected, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if !selected.Mode().IsRegular() {
		return "", "", fmt.Errorf("Go executable is not a regular file: %s", abs)
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	if !sameExecutableFile(selected, before) {
		return "", "", errors.New("Go executable changed while its file was being opened")
	}
	resolved, err := executablePathFromOpen(abs, f)
	if err != nil {
		return "", "", fmt.Errorf("resolve Go executable %q: %w", path, err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "", err
	}
	after, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	if !sameExecutableFile(before, after) {
		return "", "", errors.New("Go executable changed while its identity was being read")
	}
	// Pin the path that still names the bytes read through the handle.
	// An alias replacement must not change which executable we later invoke.
	current, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if !sameExecutableFile(after, current) {
		return "", "", errors.New("Go executable path changed while its identity was being read")
	}
	return resolved, hex.EncodeToString(h.Sum(nil)), nil
}

func sameExecutableFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode()
}

func LoadContract(path string) (Contract, error) {
	f, err := os.Open(path)
	if err != nil {
		return Contract{}, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() > 1024*1024 {
		return Contract{}, errors.New("acceptance contract exceeds 1 MiB or cannot be inspected")
	}
	dec := json.NewDecoder(io.LimitReader(f, 1024*1024))
	dec.DisallowUnknownFields()
	var c Contract
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return c, errors.New("acceptance contract must contain exactly one JSON object")
	}
	return c, c.Validate()
}

func (c Contract) Validate() error {
	if strings.TrimSpace(c.Task) == "" || strings.TrimSpace(c.Authority) == "" || len(c.Obligations) == 0 || len(c.Obligations) > 32 {
		return errors.New("acceptance requires task, authority and 1..32 obligations")
	}
	seen := map[string]bool{}
	reproducer := false
	for _, o := range c.Obligations {
		if o.ID == "" || seen[o.ID] || strings.TrimSpace(o.Description) == "" {
			return errors.New("acceptance obligations require unique IDs and descriptions")
		}
		seen[o.ID] = true
		if !regexp.MustCompile(`^Test[A-Za-z0-9_]+$`).MatchString(o.Test) {
			return fmt.Errorf("%s: require one exact Go test name", o.ID)
		}
		if o.Package != "." && (!strings.HasPrefix(o.Package, "./") || strings.Contains(o.Package, "..") || strings.ContainsAny(o.Package, "\\\n\r\t ")) {
			return fmt.Errorf("%s: package must be one workspace-relative package", o.ID)
		}
		if !strings.HasSuffix(o.TestFile, "_test.go") {
			return fmt.Errorf("%s: regression test file is required", o.ID)
		}
		reproducer = reproducer || o.Reproducer
	}
	if !reproducer {
		return errors.New("Go bug-fix acceptance requires a reproducer obligation")
	}
	return nil
}

// Snapshot includes file names, modes and contents, including dirty and
// untracked files. Runtime .nerd state and Git administration are excluded;
// project configuration and agent definitions are included explicitly.
// Symlinks are rejected: an external target cannot supply bounded evidence.
func Snapshot(ctx context.Context, root string) (string, error) {
	m, err := SnapshotManifest(ctx, root)
	if err != nil {
		return "", err
	}
	return m.Digest(), nil
}

// Manifest is a snapshot's per-file record, in walk order. Its Digest is the
// Snapshot digest; two manifests can also name the files that differ, so a
// witness invalidated by a change says which file changed.
type Manifest struct {
	entries []manifestEntry
}

type manifestEntry struct {
	path string
	line string
}

// Digest is the snapshot digest of the manifest.
func (m Manifest) Digest() string {
	h := sha256.New()
	for _, e := range m.entries {
		io.WriteString(h, e.line)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Len is the number of files the manifest certifies.
func (m Manifest) Len() int { return len(m.entries) }

// ChangedPaths lists, sorted, every path added, removed, or changed in mode
// or content between before and after.
func ChangedPaths(before, after Manifest) []string {
	was := make(map[string]string, len(before.entries))
	for _, e := range before.entries {
		was[e.path] = e.line
	}
	var changed []string
	for _, e := range after.entries {
		line, ok := was[e.path]
		if !ok || line != e.line {
			changed = append(changed, e.path)
		}
		delete(was, e.path)
	}
	for p := range was {
		changed = append(changed, p)
	}
	sort.Strings(changed)
	return changed
}

// SnapshotManifest walks root as Snapshot does and keeps each file's record.
func SnapshotManifest(ctx context.Context, root string) (Manifest, error) {
	if strings.TrimSpace(root) == "" {
		return Manifest{}, errors.New("explicit workspace required for evidence")
	}
	root, err := tools.CanonicalWorkspaceRoot(root)
	if err != nil {
		return Manifest{}, err
	}
	mem, err := workspace.For(root)
	if err != nil {
		return Manifest{}, err
	}
	if err := mem.Refresh(); err != nil {
		return Manifest{}, err
	}
	var m Manifest
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		// Project configuration and agent definitions are evidence even
		// though .nerd is otherwise never a member. This exception is
		// purpose-specific to the snapshot; other walkers do not copy it.
		if d.IsDir() {
			if slash == ".nerd" || slash == ".nerd/agents" || strings.HasPrefix(slash, ".nerd/agents/") {
				return nil
			}
			if !mem.IncludesDir(slash) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(slash, ".nerd/") {
			if slash != ".nerd/config.json" && !strings.HasPrefix(slash, ".nerd/agents/") {
				return nil
			}
		} else if !mem.Includes(slash) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("snapshot cannot certify non-regular file %s", rel)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		fh := sha256.New()
		_, copyErr := io.Copy(fh, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		m.entries = append(m.entries, manifestEntry{path: slash, line: fmt.Sprintf("%q:%o:%x\n", slash, info.Mode(), fh.Sum(nil))})
		return nil
	})
	if err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func Begin(ctx context.Context, root string, c Contract) (*Transaction, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("explicit workspace required for acceptance")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	root, err := tools.CanonicalWorkspaceRoot(root)
	if err != nil {
		return nil, err
	}
	c.Obligations = append([]Obligation(nil), c.Obligations...)
	encoded, _ := json.Marshal(c)
	tx := &Transaction{root: root, contract: c, protected: map[string]string{}, report: Report{Contract: c, ContractID: digest(encoded), Status: "unverified"}}
	tx.env = os.Environ()
	sort.Strings(tx.env)
	tx.goPath, err = exec.LookPath("go")
	if err != nil {
		return nil, err
	}
	tx.goPath, tx.goExecutableHash, err = executableIdentity(tx.goPath)
	if err != nil {
		return nil, fmt.Errorf("pin Go executable: %w", err)
	}
	tx.report.Before, err = Snapshot(ctx, root)
	if err != nil {
		return nil, err
	}
	tx.protected, err = VerificationInputs(ctx, root)
	if err != nil {
		return nil, err
	}
	testsByPackage := map[string]map[string][]string{}
	for _, o := range c.Obligations {
		path, err := tools.ResolveWorkspacePath(ctx, root, o.TestFile)
		if err != nil {
			return nil, err
		}
		tests := testsByPackage[o.Package]
		if tests == nil {
			tests, err = tx.activeTestSources(ctx, o.Package)
			if err != nil {
				return nil, err
			}
			testsByPackage[o.Package] = tests
		}
		sources := tests[o.Test]
		if len(sources) > 1 {
			return nil, fmt.Errorf("%s: selected test %s is ambiguous across active files in %s", o.ID, o.Test, o.Package)
		}
		if len(sources) != 1 || sources[0] != path {
			return nil, fmt.Errorf("%s: test_file must define the selected test in its active package (%s)", o.ID, o.TestFile)
		}
		w := tx.run(ctx, o, tx.report.Before)
		tx.report.Baseline = append(tx.report.Baseline, w)
		if o.Reproducer && w.Status != "failed" {
			return nil, fmt.Errorf("%s: reproducer must demonstrably fail before editing (got %s: %s)", o.ID, w.Status, w.Detail)
		}
		if !o.Reproducer && w.Status != "passed" {
			return nil, fmt.Errorf("%s: regression baseline must pass (got %s)", o.ID, w.Status)
		}
	}
	after, err := Snapshot(ctx, root)
	if err != nil {
		return nil, err
	}
	if after != tx.report.Before {
		return nil, errors.New("workspace changed while recording acceptance baseline")
	}
	return tx, nil
}

// activeTestSources binds test event names to files selected by the pinned Go
// command, with the same environment and package used for the test witness.
func (tx *Transaction) activeTestSources(ctx context.Context, pkg string) (map[string][]string, error) {
	dir, err := tools.ResolveWorkspaceDir(ctx, tx.root, pkg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tx.goPath, "list", "-json", pkg)
	cmd.Dir, cmd.Env = tx.root, tx.env
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := processutil.Run(cmd); err != nil {
		return nil, fmt.Errorf("cannot determine active Go test files for %s: %w", pkg, err)
	}
	var listing struct {
		Dir          string
		TestGoFiles  []string
		XTestGoFiles []string
	}
	if err := json.Unmarshal(out.Bytes(), &listing); err != nil || filepath.Clean(listing.Dir) != dir {
		return nil, fmt.Errorf("cannot determine active Go test files for %s from package listing", pkg)
	}
	tests := map[string][]string{}
	for _, name := range append(listing.TestGoFiles, listing.XTestGoFiles...) {
		path, err := tools.ResolveWorkspacePath(ctx, tx.root, filepath.Join(dir, name))
		if err != nil || filepath.Dir(path) != dir {
			return nil, fmt.Errorf("unexpected active Go test file %q in %s", name, pkg)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if tx.protected[path] != verificationInputIdentity(info.Mode(), data) {
			return nil, fmt.Errorf("active Go test file is outside or differs from the pinned inputs: %s", path)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				tests[fn.Name.Name] = append(tests[fn.Name.Name], path)
			}
		}
	}
	return tests, nil
}

func (tx *Transaction) Verify(ctx context.Context) Report {
	r := tx.report
	r.Witnesses = nil
	r.Unknown = nil
	r.Status = "unverified"
	after, err := Snapshot(ctx, tx.root)
	if err != nil {
		r.Unknown = append(r.Unknown, err.Error())
		return r
	}
	r.After = after
	inputs, inputErr := VerificationInputs(ctx, tx.root)
	if inputErr != nil || len(inputs) != len(tx.protected) {
		r.Unknown = append(r.Unknown, "verification inputs added, removed, or unreadable")
	}
	for path, want := range tx.protected {
		if got := inputs[path]; got != want {
			r.Unknown = append(r.Unknown, "verification input changed or disappeared: "+path)
		}
	}
	if after == r.Before {
		r.Unknown = append(r.Unknown, "no artifact change")
	}
	for _, o := range tx.contract.Obligations {
		r.Witnesses = append(r.Witnesses, tx.run(ctx, o, after))
	}
	current, err := Snapshot(ctx, tx.root)
	if err != nil || current != after {
		r.Unknown = append(r.Unknown, "workspace changed during verification")
	}
	for _, w := range r.Witnesses {
		if w.Status != "passed" {
			r.Unknown = append(r.Unknown, w.Obligation+": "+w.Status)
		}
		for _, baseline := range r.Baseline {
			if baseline.Obligation == w.Obligation && (baseline.ExecutableSHA256 != w.ExecutableSHA256 || w.ExecutableSHA256 != w.ExecutableAfterSHA256) {
				r.Unknown = append(r.Unknown, w.Obligation+": verification executable changed")
			}
			if baseline.Obligation == w.Obligation && (baseline.Toolchain != w.Toolchain || baseline.Environment != w.Environment) {
				r.Unknown = append(r.Unknown, w.Obligation+": verification environment changed")
			}
		}
	}
	if len(r.Unknown) == 0 {
		r.Status = "verified"
	}
	return r
}

// This first contract supports source bug fixes with caller-owned tests and
// build configuration. Changing tests, fixtures or module selection requires
// a newly reviewed contract, rather than silently weakening its witnesses.
// VerificationInputs measures the existing Go tests, module files and testdata
// used by the source-acceptance contract. Keys are absolute workspace paths;
// values bind file modes and content digests. Mission admission uses the same
// oracle boundary.
func VerificationInputs(ctx context.Context, root string) (map[string]string, error) {
	mem, err := workspace.For(root)
	if err != nil {
		return nil, err
	}
	if err := mem.Refresh(); err != nil {
		return nil, err
	}
	inputs := map[string]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if d.IsDir() {
			if !mem.IncludesDir(slash) {
				return fs.SkipDir
			}
			return nil
		}
		if !mem.Includes(slash) {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, "_test.go") && name != "nerd.md" && name != "go.mod" && name != "go.sum" && name != "go.work" && name != "go.work.sum" && !strings.Contains("/"+filepath.ToSlash(rel), "/testdata/") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("verification input is not a regular file: %s", rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		inputs[path] = verificationInputIdentity(info.Mode(), data)
		return nil
	})
	return inputs, err
}

func verificationInputIdentity(mode fs.FileMode, data []byte) string {
	return fmt.Sprintf("%o:%s", mode, digest(data))
}

func (tx *Transaction) Unverified(reason string) Report {
	r := tx.report
	r.Status = "unverified"
	r.Unknown = []string{reason}
	return r
}

// Persist writes the machine-readable witness beside runtime state, outside
// the snapshot input set. Rename publishes a complete report atomically.
func Persist(root string, r Report) (string, error) {
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.ContractID) || (r.After != "" && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.After)) {
		return "", errors.New("invalid evidence identity")
	}
	dir, err := tools.ResolveWorkspacePath(context.Background(), root, filepath.Join(".nerd", "evidence"))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "report-*.tmp")
	if err != nil {
		return "", err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, r.ContractID+"-"+short(r.After)+".json")
	if err = os.Rename(temp, path); err != nil {
		return "", err
	}
	return path, nil
}

func (r Report) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Acceptance: %s (snapshot %s).", r.Status, short(r.After))
	for _, w := range r.Witnesses {
		fmt.Fprintf(&b, "\n- %s: %s", w.Obligation, w.Status)
	}
	for _, u := range r.Unknown {
		fmt.Fprintf(&b, "\n- Unverified: %s", u)
	}
	return b.String()
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (tx *Transaction) run(ctx context.Context, o Obligation, snapshot string) Witness {
	start := time.Now()
	w := Witness{Obligation: o.ID, Snapshot: snapshot, Status: "unverified", Command: []string{"go", "test", "-json", "-count=1", "-run", "^" + regexp.QuoteMeta(o.Test) + "$", o.Package}}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	_, executableHash, identityErr := executableIdentity(tx.goPath)
	if identityErr != nil {
		w.Detail = "cannot inspect Go executable: " + identityErr.Error()
		w.Duration = time.Since(start)
		return w
	}
	w.ExecutableSHA256 = executableHash
	if executableHash != tx.goExecutableHash {
		w.Detail = "Go executable changed since acceptance baseline"
		w.Duration = time.Since(start)
		return w
	}
	versionCmd := exec.CommandContext(ctx, tx.goPath, "version")
	versionCmd.Dir, versionCmd.Env = tx.root, tx.env
	version, err := processutil.CombinedOutput(versionCmd)
	if err != nil {
		w.Detail = err.Error()
		w.Duration = time.Since(start)
		return w
	}
	w.Toolchain = strings.TrimSpace(string(version))
	// Pin process environment at acceptance, including PATH and workspace
	// selection. Boot cannot change the verifier's inputs mid-transaction.
	goEnv := exec.CommandContext(ctx, tx.goPath, "env", "-json")
	goEnv.Dir, goEnv.Env = tx.root, tx.env
	effective, envErr := processutil.CombinedOutput(goEnv)
	if envErr != nil {
		w.Detail = "cannot inspect verification environment: " + envErr.Error()
		w.Duration = time.Since(start)
		return w
	}
	// Go emits a fresh temporary directory in its diagnostic prefix-map on
	// every `go env` call. Normalize only that generated source path; retain
	// every effective compiler, target, tag and module setting in the identity.
	var effectiveConfig map[string]any
	if err := json.Unmarshal(effective, &effectiveConfig); err != nil {
		w.Detail = "invalid go env response"
		w.Duration = time.Since(start)
		return w
	}
	if flags, ok := effectiveConfig["GOGCCFLAGS"].(string); ok {
		effectiveConfig["GOGCCFLAGS"] = regexp.MustCompile(`-ffile-prefix-map=.+?go-build[0-9]+=/tmp/go-build`).ReplaceAllString(flags, "-ffile-prefix-map=<go-work>=/tmp/go-build")
	}
	effective, _ = json.Marshal(effectiveConfig)
	w.Environment = digest(append([]byte(strings.Join(tx.env, "\n")), effective...))
	cmd := exec.CommandContext(ctx, tx.goPath, w.Command[1:]...)
	cmd.Dir = tx.root
	cmd.Env = tx.env
	out, err := processutil.CombinedOutput(cmd)
	w.OutputHash = digest(out)
	w.Duration = time.Since(start)
	_, executableHashAfter, identityErr := executableIdentity(tx.goPath)
	w.ExecutableAfterSHA256 = executableHashAfter
	if identityErr != nil || executableHashAfter != w.ExecutableSHA256 {
		w.Detail = "Go executable changed during verification"
		if identityErr != nil {
			w.Detail += ": " + identityErr.Error()
		}
		return w
	}
	if ctx.Err() != nil {
		w.Detail = ctx.Err().Error()
		return w
	}
	var testPass, testFail, packagePass bool
	for _, line := range strings.Split(string(out), "\n") {
		var event struct {
			Action string
			Test   string
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if event.Test == o.Test {
			testPass = testPass || event.Action == "pass"
			testFail = testFail || event.Action == "fail"
		}
		packagePass = packagePass || (event.Test == "" && event.Action == "pass")
	}
	if err == nil && testPass && packagePass {
		w.Status = "passed"
	} else if err != nil && testFail {
		w.Status = "failed"
	} else {
		w.Detail = "test did not supply an executed pass/fail witness"
	}
	return w
}

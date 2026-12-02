package selfrestart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func fakeIdentity(path, build string, size int64) Identity {
	return Identity{Path: path, Size: size, ModTime: time.Unix(1700000000, 0), Inode: 7, Build: build}
}

// A rebuilt binary restarts the session only when it is idle: a turn in
// progress is never interrupted, and a rewrite with the same identity is no
// rebuild.
func TestRestarter_WaitsForIdle(t *testing.T) {
	old := fakeIdentity("/bin/nerd", "aaaa", 10)
	r := NewRestarter(old, t.TempDir(), func(string, []string, []string) error { return nil })
	if r.BinaryChanged(old) || r.ShouldRestart(false) {
		t.Fatal("the same build counted as a rebuild")
	}
	if !r.BinaryChanged(fakeIdentity("/bin/nerd", "bbbb", 11)) {
		t.Fatal("a rebuild was not recorded")
	}
	if r.ShouldRestart(true) {
		t.Fatal("a busy session would be restarted")
	}
	if !r.ShouldRestart(false) {
		t.Fatal("an idle session with a pending rebuild would not restart")
	}
}

func TestRestarter_TracksDistinctPendingIdentities(t *testing.T) {
	old := fakeIdentity("/bin/nerd", "a", 10)
	for _, dimension := range []string{"size", "time", "inode"} {
		t.Run(dimension, func(t *testing.T) {
			r := NewRestarter(old, t.TempDir(), nil)
			next := old
			switch dimension {
			case "size":
				next.Size++
			case "time":
				next.ModTime = next.ModTime.Add(-time.Second)
			case "inode":
				next.Inode++
			}
			if !r.BinaryChanged(next) {
				t.Fatal("changed identity was ignored")
			}
			next.Build = "display-only change"
			if r.BinaryChanged(next) {
				t.Fatal("pending identity was admitted twice")
			}
			if r.BinaryChanged(old) || r.ShouldRestart(false) {
				t.Fatal("return to running identity left a stale pending build")
			}
		})
	}
}

// The session reaches the new process through the restore flag: the exec
// gets the new build's path and the process's own arguments with the flag
// naming a file that reads back as the session, once.
func TestRestarter_ExecsTheNewBuildWithTheSession(t *testing.T) {
	var gotArgv0 string
	var gotArgv []string
	r := NewRestarter(fakeIdentity("/bin/nerd", "aaaa", 10), t.TempDir(), func(argv0 string, argv []string, _ []string) error {
		gotArgv0, gotArgv = argv0, argv
		return nil
	})
	r.BinaryChanged(fakeIdentity("/opt/nerd-new", "bbbb", 11))
	if got := r.CurrentPath(); got != "/bin/nerd" {
		t.Fatalf("CurrentPath = %q, want /bin/nerd", got)
	}
	st := State{
		SessionID:   "sess-1",
		WorkMode:    "yolo",
		Brief:       "fix the retry loop",
		Queued:      []string{"then run the tests"},
		Draft:       "half typed",
		Recurse:     true,
		RecurseArgs: []string{"--waves", "2", "session"},
	}
	if err := r.Restart(st, []string{"nerd", "chat", RestoreFlag, "/stale.json"}); err != nil {
		t.Fatal(err)
	}
	if gotArgv0 != "/opt/nerd-new" || len(gotArgv) != 4 || gotArgv[2] != RestoreFlag || gotArgv[1] != "chat" {
		t.Fatalf("exec %q %q; want the new build, the old args, one restore flag", gotArgv0, gotArgv)
	}
	back, err := ReadState(gotArgv[3])
	if err != nil {
		t.Fatal(err)
	}
	if back.SessionID != "sess-1" || back.WorkMode != "yolo" || back.Brief != st.Brief || len(back.Queued) != 1 || back.Draft != st.Draft || !back.Recurse || len(back.RecurseArgs) != 3 || back.RecurseArgs[2] != "session" || back.OldBuild != "aaaa" || back.NewBuild != "bbbb" {
		t.Fatalf("restored %+v", back)
	}
	if _, err := ReadState(gotArgv[3]); err == nil {
		t.Fatal("a restore file applied twice")
	}
}

// An exec that fails leaves the old process running with the rebuild still
// pending, removes the restore file, and says why.
func TestRestarter_AFailedExecKeepsTheOldProcess(t *testing.T) {
	dir := t.TempDir()
	r := NewRestarter(fakeIdentity("/bin/nerd", "aaaa", 10), dir, func(string, []string, []string) error {
		return errors.New("exec format error")
	})
	r.BinaryChanged(fakeIdentity("/bin/nerd", "bbbb", 11))
	err := r.Restart(State{SessionID: "s"}, []string{"nerd"})
	if err == nil || !strings.Contains(err.Error(), "keeps running") || !strings.Contains(err.Error(), "exec format error") {
		t.Fatalf("Restart = %v", err)
	}
	if _, pending := r.Pending(); !pending {
		t.Fatal("the rebuild stopped being pending after a failed exec")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a failed exec left a restore file: %v", entries)
	}
}

// A failed exec can be retried with fresh session state, whether the same
// build is still pending or a later rebuild has superseded it.
func TestRestarter_RetriesWithFreshStateAfterExecFailure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		rebuilt bool
	}{
		{name: "same pending build"},
		{name: "newer pending build", rebuilt: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			execErr := errors.New("exec rejected")
			var failedPath string
			failedCalls := 0
			old := fakeIdentity("/bin/nerd", "running", 10)
			next := fakeIdentity("/bin/nerd", "first rebuild", 11)
			r := NewRestarter(old, t.TempDir(), func(_ string, argv []string, _ []string) error {
				failedCalls++
				if len(argv) != 4 || argv[2] != RestoreFlag {
					t.Fatalf("failed exec argv = %q, want program, chat and restore flag with path", argv)
				}
				failedPath = argv[3]
				return execErr
			})
			if !r.BinaryChanged(next) {
				t.Fatal("initial rebuild was ignored")
			}
			args := []string{"nerd", "chat", RestoreFlag, "/stale.json"}
			before := slices.Clone(args)
			if err := r.Restart(State{SessionID: "before failure"}, args); !errors.Is(err, execErr) {
				t.Fatalf("first Restart error = %v, want wrapped exec error", err)
			}
			if _, err := os.Stat(failedPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed handoff remains: stat error = %v", err)
			}
			if tt.rebuilt {
				next = fakeIdentity("/bin/nerd", "later rebuild", 12)
				if !r.BinaryChanged(next) {
					t.Fatal("later rebuild was ignored after exec failure")
				}
			}
			if r.BinaryChanged(next) {
				t.Fatal("duplicate pending build was admitted after exec failure")
			}
			pending, ok := r.Pending()
			if !ok || pending != next || !r.ShouldRestart(false) || r.ShouldRestart(true) {
				t.Fatalf("retry lost pending build or idle guard: pending = %+v, present = %v", pending, ok)
			}
			want := State{
				SessionID: "after failure", WorkMode: "safe", Brief: "resume updated work",
				Queued: []string{"run tests"}, Draft: "updated draft", Recurse: true,
				RecurseArgs: []string{"session"}, Interrupted: []string{"background analysis"},
			}
			retryCalls := 0
			r.SetExec(func(path string, argv []string, _ []string) error {
				retryCalls++
				if path != next.Path || len(argv) != 4 || argv[0] != "nerd" || argv[1] != "chat" || argv[2] != RestoreFlag {
					t.Fatalf("retry exec = %q %q, want pending build and original args with one restore flag", path, argv)
				}
				got, err := ReadState(argv[3])
				if err != nil {
					t.Fatal(err)
				}
				expected := want
				expected.Version, expected.OldBuild, expected.NewBuild = stateVersion, old.Build, next.Build
				if diff := cmp.Diff(expected, got); diff != "" {
					t.Errorf("retry state mismatch (-want +got):\n%s", diff)
				}
				if _, err := ReadState(argv[3]); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("retry handoff is replayable: error = %v", err)
				}
				return nil
			})
			if err := r.Restart(want, args); err != nil {
				t.Fatal(err)
			}
			if failedCalls != 1 || retryCalls != 1 {
				t.Errorf("exec calls = (%d failed, %d retry), want (1, 1)", failedCalls, retryCalls)
			}
			if diff := cmp.Diff(before, args); diff != "" {
				t.Errorf("Restart mutated caller args (-want +got):\n%s", diff)
			}
			if want.Version != 0 || want.OldBuild != "" || want.NewBuild != "" {
				t.Errorf("Restart mutated caller state: %+v", want)
			}
		})
	}
}

func TestRestarter_PreservesExecAndCleanupErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		consumed     bool
		blockCleanup bool
	}{
		{name: "restore file removed after exec failure"},
		{name: "already consumed restore file", consumed: true},
		{name: "restore cleanup fails", blockCleanup: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			execErr := errors.New("exec rejected")
			var restorePath string
			r := NewRestarter(fakeIdentity("/bin/nerd", "aaaa", 10), t.TempDir(), func(_ string, argv []string, _ []string) error {
				if len(argv) != 3 || argv[1] != RestoreFlag {
					t.Fatalf("exec argv = %q, want program and restore flag with path", argv)
				}
				restorePath = argv[2]
				if tt.consumed || tt.blockCleanup {
					if err := os.Remove(restorePath); err != nil {
						t.Fatal(err)
					}
				}
				if tt.blockCleanup {
					if err := os.Mkdir(restorePath, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(restorePath, "occupied"), []byte("keep"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return execErr
			})
			next := fakeIdentity("/bin/nerd", "bbbb", 11)
			r.BinaryChanged(next)
			err := r.Restart(State{SessionID: "s"}, []string{"nerd"})
			if !errors.Is(err, execErr) {
				t.Fatalf("Restart error = %v, want wrapped exec error", err)
			}
			var pathErr *os.PathError
			if got := errors.As(err, &pathErr); got != tt.blockCleanup {
				t.Fatalf("Restart cleanup error present = %v, want %v; error = %v", got, tt.blockCleanup, err)
			}
			if tt.blockCleanup {
				if pathErr.Op != "remove" || pathErr.Path != restorePath {
					t.Errorf("cleanup error = %+v, want remove of %q", pathErr, restorePath)
				}
			} else if _, err := os.Stat(restorePath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("restore file remains after exec failure: stat error = %v", err)
			}
			pending, ok := r.Pending()
			if !ok {
				t.Fatal("exec failure cleared the pending build")
			}
			if diff := cmp.Diff(next, pending); diff != "" {
				t.Errorf("pending build mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRestarter_DoesNotExecWithoutSavedState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		pending   bool
		blockDir  bool
		blockFile bool
	}{
		{name: "no pending build"},
		{name: "state directory is a file", pending: true, blockDir: true},
		{name: "restore destination is a directory", pending: true, blockFile: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "state")
			if tt.blockDir {
				if err := os.WriteFile(dir, []byte("occupied"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.blockFile {
				path := filepath.Join(dir, fmt.Sprintf("restore-%d.json", os.Getpid()))
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			r := NewRestarter(fakeIdentity("/bin/nerd", "aaaa", 10), dir, func(string, []string, []string) error {
				called = true
				return errors.New("unexpected exec")
			})
			next := fakeIdentity("/bin/nerd", "bbbb", 11)
			if tt.pending {
				r.BinaryChanged(next)
			}
			err := r.Restart(State{SessionID: "must-not-resume"}, []string{"nerd"})
			if err == nil {
				t.Fatal("Restart accepted a restart without saved state")
			}
			if called {
				t.Fatal("Restart invoked exec without saved state")
			}
			var pathErr *os.PathError
			if tt.blockDir && !errors.As(err, &pathErr) {
				t.Errorf("Restart error = %v, want wrapped filesystem error", err)
			}
			if tt.blockFile {
				var linkErr *os.LinkError
				if !errors.As(err, &linkErr) {
					t.Errorf("Restart error = %v, want wrapped rename error", err)
				}
			}
			pending, ok := r.Pending()
			if ok != tt.pending {
				t.Fatalf("Pending = %v, want %v", ok, tt.pending)
			}
			if ok {
				if diff := cmp.Diff(next, pending); diff != "" {
					t.Errorf("pending build mismatch (-want +got):\n%s", diff)
				}
			} else if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Restart without pending build touched state directory: stat error = %v", err)
			}
		})
	}
}

// The watcher reports a rebuild that replaces the executable by rename and
// one that rewrites it in place, once each has settled into a Go binary.
func TestWatch_SeesARenameOverAndAnInPlaceWrite(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "nerd")
	if err := os.WriteFile(path, binary, 0o755); err != nil {
		t.Fatal(err)
	}
	start, err := IdentityOf(path)
	if err != nil {
		t.Fatal(err)
	}
	changes := make(chan Identity, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := Watch(ctx, path, func(id Identity) { changes <- id }); err != nil {
		t.Fatal(err)
	}
	await := func(what string) Identity {
		t.Helper()
		select {
		case id := <-changes:
			return id
		case <-time.After(10 * time.Second):
			t.Fatalf("no change seen after %s", what)
			return Identity{}
		}
	}

	tmp := filepath.Join(dir, "nerd.new")
	if err := os.WriteFile(tmp, append(append([]byte{}, binary...), []byte("rebuild-1")...), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	renamed := await("a rename over")
	if !start.Changed(renamed) {
		t.Fatal("the rename over reported the old identity")
	}

	if err := os.WriteFile(path, append(append([]byte{}, binary...), []byte("rebuild-22")...), 0o755); err != nil {
		t.Fatal(err)
	}
	written := await("an in-place write")
	if !renamed.Changed(written) {
		t.Fatal("the in-place write reported the previous identity")
	}
}

func TestCleanExecutablePath_StripsDeletedSuffix(t *testing.T) {
	if got := CleanExecutablePath("/workspace/nerd (deleted)"); got != "/workspace/nerd" {
		t.Fatalf("CleanExecutablePath = %q, want /workspace/nerd", got)
	}
	if path, err := ExecutablePath(); err != nil || path == "" || strings.HasSuffix(path, " (deleted)") {
		t.Fatalf("ExecutablePath = %q, %v", path, err)
	}
}

func TestRestoreArgs_ReplacesFlagsWithoutMutatingInput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "empty", want: []string{RestoreFlag, "/new.json"}},
		{name: "no restore flag", args: []string{"nerd", "chat", "--verbose"}, want: []string{"nerd", "chat", "--verbose", RestoreFlag, "/new.json"}},
		{name: "double dash separate", args: []string{"nerd", RestoreFlag, "/old.json", "chat"}, want: []string{"nerd", "chat", RestoreFlag, "/new.json"}},
		{name: "single dash separate", args: []string{"nerd", "-restore-session", "/old.json", "chat"}, want: []string{"nerd", "chat", RestoreFlag, "/new.json"}},
		{name: "double dash equals", args: []string{"nerd", "--restore-session=/old.json", "chat"}, want: []string{"nerd", "chat", RestoreFlag, "/new.json"}},
		{name: "single dash equals", args: []string{"nerd", "-restore-session=/old.json", "chat"}, want: []string{"nerd", "chat", RestoreFlag, "/new.json"}},
		{name: "multiple stale flags", args: []string{"nerd", RestoreFlag, "/first.json", "-restore-session=/second.json", "chat"}, want: []string{"nerd", "chat", RestoreFlag, "/new.json"}},
		{name: "missing trailing value", args: []string{"nerd", RestoreFlag}, want: []string{"nerd", RestoreFlag, "/new.json"}},
		{name: "similar flag preserved", args: []string{"nerd", "--restore-session-extra=value"}, want: []string{"nerd", "--restore-session-extra=value", RestoreFlag, "/new.json"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Spare capacity makes accidental reuse of the caller's backing array visible.
			args := make([]string, len(tt.args), len(tt.args)+4)
			copy(args, tt.args)
			backing := args[:cap(args)]
			for i := len(args); i < len(backing); i++ {
				backing[i] = "caller-owned"
			}
			before := slices.Clone(backing)
			got := RestoreArgs(args, "/new.json")
			if !slices.Equal(got, tt.want) {
				t.Fatalf("RestoreArgs() = %q, want %q", got, tt.want)
			}
			if !slices.Equal(backing, before) {
				t.Fatalf("RestoreArgs changed caller storage: got %q, want %q", backing, before)
			}
			if again := RestoreArgs(got, "/new.json"); !slices.Equal(again, tt.want) {
				t.Fatalf("RestoreArgs repeated = %q, want %q", again, tt.want)
			}
		})
	}
}

func TestReadState_RejectsInvalidRestoreFiles(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		data       string
		missing    bool
		checkError func(*testing.T, error)
	}{
		{name: "missing file", missing: true, checkError: func(t *testing.T, err error) {
			t.Helper()
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadState error = %v, want os.ErrNotExist", err)
			}
		}},
		{name: "malformed JSON", data: `{"version":1,`, checkError: func(t *testing.T, err error) {
			t.Helper()
			var syntaxErr *json.SyntaxError
			if !errors.As(err, &syntaxErr) {
				t.Fatalf("ReadState error = %v, want *json.SyntaxError", err)
			}
		}},
		{name: "wrong field type", data: `{"version":1,"session_id":42}`, checkError: func(t *testing.T, err error) {
			t.Helper()
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) {
				t.Fatalf("ReadState error = %v, want *json.UnmarshalTypeError", err)
			}
		}},
		{name: "unsupported version", data: `{"version":2,"session_id":"must-not-resume"}`},
		{name: "missing version", data: `{"session_id":"must-not-resume"}`},
		{name: "null state", data: `null`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "restore.json")
			if !tt.missing {
				if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ReadState(path)
			if err == nil {
				t.Fatal("ReadState accepted an invalid restore file")
			}
			if tt.checkError != nil {
				tt.checkError(t, err)
			}
			if diff := cmp.Diff(State{}, got); diff != "" {
				t.Errorf("ReadState returned partial state (-want +got):\n%s", diff)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid restore file remains replayable: stat error = %v", err)
			}
		})
	}
}

func TestIdentity_ChangedIgnoresBuildLabel(t *testing.T) {
	t.Parallel()
	base := Identity{Path: "/bin/nerd", Size: 10, ModTime: time.Unix(1000, 0).UTC(), Inode: 7, Build: "a"}
	if base.Changed(base) {
		t.Fatal("identical identity reports Changed")
	}
	displayOnly := base
	displayOnly.Build = "display-only change"
	if base.Changed(displayOnly) {
		t.Fatal("build label change reports Changed")
	}
	sized := base
	sized.Size++
	if !base.Changed(sized) {
		t.Fatal("size change was ignored")
	}
	timed := base
	timed.ModTime = base.ModTime.Add(time.Second)
	if !base.Changed(timed) {
		t.Fatal("modtime change was ignored")
	}
	inoded := base
	inoded.Inode++
	if !base.Changed(inoded) {
		t.Fatal("inode change was ignored")
	}
}

func TestIdentityOf_SeesRealFileAndMissingFile(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "no-such-binary")
	if _, err := IdentityOf(missing); err == nil {
		t.Fatal("IdentityOf accepted a missing file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "nerd")
	if err := os.WriteFile(path, []byte("not a go binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	first, err := IdentityOf(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Path != path {
		t.Fatalf("IdentityOf Path = %q, want %q", first.Path, path)
	}
	if first.Size != int64(len("not a go binary")) {
		t.Fatalf("IdentityOf Size = %d, want %d", first.Size, len("not a go binary"))
	}
	if !strings.HasPrefix(first.Build, "built ") {
		t.Fatalf("IdentityOf Build = %q, want fallback built label", first.Build)
	}
	second, err := IdentityOf(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Changed(second) {
		t.Fatal("unchanged file reports Changed")
	}
}

func TestWriteState_ReadState_RoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := State{SessionID: "s1", WorkMode: "work", Brief: "brief", Queued: []string{"a"}, Draft: "draft", Recurse: true, RecurseArgs: []string{"--x"}, Interrupted: []string{"job"}}
	path, err := WriteState(dir, in)
	if err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatal("WriteState returned an empty path")
	}
	got, err := ReadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 {
		t.Fatalf("ReadState Version = %d, want 1", got.Version)
	}
	in.Version = 1
	if diff := cmp.Diff(in, got); diff != "" {
		t.Fatalf("round trip mismatch (-want +got):\n%s", diff)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore file remains replayable: stat error = %v", err)
	}
	if _, err := ReadState(path); err == nil {
		t.Fatal("second ReadState accepted a consumed restore file")
	}
}

func TestRunChild_SucceedsWithZeroExit(t *testing.T) {
	if os.Getenv("SELFRESTART_ZERO_CHILD") == "1" {
		os.Exit(0)
	}
	t.Setenv("SELFRESTART_ZERO_CHILD", "1")
	code, err := runChild(os.Args[0], []string{"child", "-test.run=^TestRunChild_SucceedsWithZeroExit$"}, os.Environ())
	if err != nil || code != 0 {
		t.Fatalf("runChild = %d, %v; want exit status 0", code, err)
	}
}

func TestWatch_RejectsUnwatchableDirectory(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	missing := filepath.Join(t.TempDir(), "no-such-dir", "nerd")
	if err := Watch(ctx, missing, func(Identity) {
		t.Error("changed called for an unwatcheable directory")
	}); err == nil {
		t.Fatal("Watch accepted an unwatcheable directory")
	}
}

func TestRestarter_InitialState(t *testing.T) {
	t.Parallel()
	cur := Identity{Path: "/bin/nerd", Size: 1, ModTime: time.Unix(2000, 0).UTC(), Inode: 1, Build: "a"}
	r := NewRestarter(cur, t.TempDir(), func(string, []string, []string) error { return nil })
	if got := r.CurrentPath(); got != cur.Path {
		t.Fatalf("CurrentPath = %q, want %q", got, cur.Path)
	}
	if _, ok := r.Pending(); ok {
		t.Fatal("new Restarter reports a pending build")
	}
	if r.ShouldRestart(false) {
		t.Fatal("ShouldRestart without a pending build wants a restart while idle")
	}
	if r.ShouldRestart(true) {
		t.Fatal("ShouldRestart without a pending build wants a restart while busy")
	}
	quiescent := NewRestarter(cur, t.TempDir(), nil)
	if got := quiescent.CurrentPath(); got != cur.Path {
		t.Fatalf("nil-exec CurrentPath = %q, want %q", got, cur.Path)
	}
	called := false
	r.SetExec(func(string, []string, []string) error {
		called = true
		return errors.New("boom")
	})
	next := cur
	next.Size++
	if !r.BinaryChanged(next) {
		t.Fatal("changed identity was ignored")
	}
	if err := r.Restart(State{SessionID: "x"}, []string{"nerd"}); err == nil || !called {
		t.Fatalf("Restart with replaced exec = %v, called = %v; want error and called", err, called)
	}
}

func TestReadState_ConcurrentReadersResumeOnce(t *testing.T) {
	path, err := WriteState(t.TempDir(), State{
		SessionID: "one-session",
		Draft:     strings.Repeat("saved work\n", 100000),
	})
	if err != nil {
		t.Fatal(err)
	}
	const readers = 16
	start := make(chan struct{})
	results := make(chan error, readers)
	for range readers {
		go func() {
			<-start
			_, err := ReadState(path)
			results <- err
		}()
	}
	close(start)
	var resumed int
	for range readers {
		err := <-results
		if err == nil {
			resumed++
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("concurrent read failed for a reason other than consumption: %v", err)
		}
	}
	if resumed != 1 {
		t.Fatalf("restore resumed %d times, want one", resumed)
	}
}

func TestRestartRefusesAReplacementAfterTheCandidateSettles(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "candidate")
	if err := os.WriteFile(binary, []byte("first"), 0o700); err != nil {
		t.Fatal(err)
	}
	next, err := IdentityOf(binary)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRestarter(Identity{}, filepath.Join(dir, "restore"), nil)
	r.BinaryChanged(next)
	if err := os.WriteFile(binary, []byte("replacement"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = r.Restart(State{SessionID: "saved-work"}, []string{"nerd"})
	if !errors.Is(err, ErrExecutableChanged) {
		t.Fatalf("expected changed candidate refusal, got %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "restore"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("refused handover left a restore file: %v, %v", entries, err)
	}
}

func TestReadStateRejectsDirectoryWithoutMovingItsContents(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "restore.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(path, "keep")
	if err := os.WriteFile(child, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(path); err == nil {
		t.Fatal("directory consumed as restore file")
	}
	if body, err := os.ReadFile(child); err != nil || string(body) != "original" {
		t.Fatalf("refused restore moved directory contents: %q, %v", body, err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 || entries[0].Name() != "restore.json" {
		t.Fatalf("refused restore left a staging entry: %v, %v", entries, err)
	}
}

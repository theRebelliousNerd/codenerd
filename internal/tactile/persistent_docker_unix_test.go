//go:build !windows

package tactile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ExecInContainer's argv used to carry three "--" before the container ID, so
// docker read the second "--" as the container name and every exec failed.
// The fake docker records its argv; the exec must also be audited.
func TestPersistentDockerExecInvokesDockerExecCorrectlyAndAudits(t *testing.T) {
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv")
	fakeDocker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + argvFile + "\necho hello\n"
	if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	e := &PersistentDockerExecutor{
		dockerPath: fakeDocker,
		available:  true,
		config:     DefaultContainerPoolConfig(),
		containers: map[string]*PersistentContainer{"ctr0001": {ID: "ctr0001"}},
		snapshots:  map[string]*ContainerSnapshot{},
	}
	var events []AuditEventType
	e.SetAuditCallback(func(ev AuditEvent) { events = append(events, ev.Type) })

	result, err := e.ExecInContainer(context.Background(), ContainerExecOptions{
		ContainerID: "ctr0001", Binary: "sh", Arguments: []string{"-c", "echo hi"}, WorkingDir: "/w",
	})
	if err != nil || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != "hello" {
		t.Fatalf("exec: result=%+v err=%v", result, err)
	}
	raw, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("read argv: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := []string{"exec", "-w", "/w", "--", "ctr0001", "sh", "-c", "echo hi"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("docker argv = %q, want %q", got, want)
	}
	if len(events) != 2 || events[0] != AuditEventStart || events[1] != AuditEventComplete {
		t.Fatalf("audit events = %v, want [start complete]", events)
	}
}

// IdleTimeout was configured and never enforced (gap G-P2-3): an abandoned
// environment held its container until the process exited. The health pass
// now reaps a container idle past the timeout and leaves a busy one alone.
func TestPersistentDockerReapsIdleContainers(t *testing.T) {
	fakeDocker := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(fakeDocker, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}

	now := time.Now()
	cfg := DefaultContainerPoolConfig()
	cfg.IdleTimeout = 10 * time.Minute
	e := &PersistentDockerExecutor{
		dockerPath: fakeDocker,
		available:  true,
		config:     cfg,
		containers: map[string]*PersistentContainer{
			"idlecontainer01": {ID: "idlecontainer01", CreatedAt: now.Add(-2 * time.Hour), LastExecAt: now.Add(-time.Hour)},
			"busycontainer01": {ID: "busycontainer01", CreatedAt: now.Add(-2 * time.Hour), LastExecAt: now.Add(-time.Minute)},
			"neverexecuted01": {ID: "neverexecuted01", CreatedAt: now.Add(-time.Hour)},
		},
		snapshots: map[string]*ContainerSnapshot{},
	}

	e.performHealthChecks(t.Context())

	e.mu.RLock()
	defer e.mu.RUnlock()
	if _, ok := e.containers["idlecontainer01"]; ok {
		t.Error("container idle for an hour past a 10m IdleTimeout was not reaped")
	}
	if _, ok := e.containers["neverexecuted01"]; ok {
		t.Error("container never used since creation an hour ago was not reaped")
	}
	if _, ok := e.containers["busycontainer01"]; !ok {
		t.Error("container used a minute ago was reaped")
	}
}

func TestPersistentDockerStopJoinsProbeAndRestarts(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "probe")
	t.Setenv("NERD_TEST_DOCKER_PROBE", marker)
	fakeDocker := filepath.Join(root, "docker")
	script := "#!/bin/sh\nprintf '%s' ready > \"$NERD_TEST_DOCKER_PROBE\"\nsleep 4\n"
	if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultContainerPoolConfig()
	cfg.HealthCheckInterval = 5 * time.Millisecond
	cfg.IdleTimeout = 0
	e := &PersistentDockerExecutor{
		dockerPath: fakeDocker, available: true, config: cfg,
		containers: map[string]*PersistentContainer{"test-container": {ID: "test-container"}},
	}
	t.Cleanup(func() { _ = e.Stop() })
	for range 2 {
		if err := e.Start(); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		for {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			if time.Since(started) > time.Second {
				t.Fatal("health generation did not start its probe")
			}
			time.Sleep(5 * time.Millisecond)
		}
		started = time.Now()
		if err := e.Stop(); err != nil {
			t.Fatal(err)
		}
		if time.Since(started) > time.Second {
			t.Fatal("Stop waited for the fake Docker probe instead of canceling it")
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPersistentDockerIdleReapAndExecExcludeEachOther(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NERD_TEST_DOCKER_DIR", root)
	fakeDocker := filepath.Join(root, "docker")
	script := `#!/bin/sh
case "$1" in
exec)
	touch "$NERD_TEST_DOCKER_DIR/exec"
	exec sleep 10
	;;
rm)
	touch "$NERD_TEST_DOCKER_DIR/reap"
	while [ ! -e "$NERD_TEST_DOCKER_DIR/release" ]; do sleep 0.01; done
	;;
esac
`
	if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	awaitMarker := func(name string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(root, name)); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("Docker request never reached %s", name)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	cfg := DefaultContainerPoolConfig()
	cfg.IdleTimeout = time.Minute
	now := time.Now()
	const id = "container1"
	e := &PersistentDockerExecutor{
		dockerPath: fakeDocker, available: true, config: cfg,
		containers: map[string]*PersistentContainer{id: {ID: id, CreatedAt: now.Add(-time.Hour)}},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := make(chan error, 1)
	go func() {
		result, err := e.ExecInContainer(ctx, ContainerExecOptions{ContainerID: id, Binary: "pytest"})
		if err == nil && (result == nil || !result.DaemonExitUnconfirmed || result.Killed || result.Success || result.ExitCode != -1) {
			err = fmt.Errorf("canceled client implied a daemon verdict: %+v", result)
		}
		run <- err
	}()
	awaitMarker("exec")
	if e.reapIfIdle(t.Context(), id, now) {
		t.Fatal("idle check removed a container with an admitted exec")
	}
	if _, err := os.Stat(filepath.Join(root, "reap")); !os.IsNotExist(err) {
		t.Fatalf("idle check attempted removal during an exec: %v", err)
	}
	cancel()
	select {
	case err := <-run:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("exec did not stop")
	}

	if _, err := e.ExecInContainer(t.Context(), ContainerExecOptions{ContainerID: id, Binary: "pytest"}); err == nil || !strings.Contains(err.Error(), "unconfirmed daemon exit") {
		t.Fatalf("exec admitted before the daemon's outcome was reconciled: %v", err)
	}

	reap := make(chan bool, 1)
	go func() { reap <- e.reapIfIdle(t.Context(), id, now.Add(time.Hour)) }()
	awaitMarker("reap")
	if _, err := e.ExecInContainer(t.Context(), ContainerExecOptions{ContainerID: id, Binary: "pytest"}); err == nil || !strings.Contains(err.Error(), "being reaped") {
		t.Fatalf("exec admitted while idle removal was in progress: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case removed := <-reap:
		if !removed {
			t.Fatal("idle container was not removed after the active exec released it")
		}
	case <-time.After(time.Second):
		t.Fatal("removal did not complete")
	}
}

func TestPersistentDockerRestoreRetainsRuntimeRestrictions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NERD_TEST_DOCKER_DIR", root)
	fakeDocker := filepath.Join(root, "docker")
	script := `#!/bin/sh
case "$1" in
create)
	printf '%s\n' "$@" > "$NERD_TEST_DOCKER_DIR/argv"
	if [ -e "$NERD_TEST_DOCKER_DIR/removed" ]; then
		echo restored
	else
		echo original
	fi
	;;
commit) echo sha256:fixture ;;
rm) touch "$NERD_TEST_DOCKER_DIR/removed" ;;
esac
`
	if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &PersistentDockerExecutor{
		dockerPath: fakeDocker, available: true, config: DefaultContainerPoolConfig(),
		containers: make(map[string]*PersistentContainer), snapshots: make(map[string]*ContainerSnapshot),
	}
	opts := ContainerCreateOptions{
		Name: "fixture", Image: "python:fixture", WorkingDir: "/testbed",
		NetworkMode: "none", MemoryLimit: 262144, CPULimit: 1.5,
		Mounts:  []ContainerMount{{Source: "/fixture", Target: "/data", ReadOnly: true}},
		Command: []string{"sleep", "30"},
	}
	o, err := e.CreateContainer(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := e.CreateSnapshot(t.Context(), o.ID, "test snapshot")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveContainer(t.Context(), o.ID, true); err != nil {
		t.Fatal(err)
	}
	// Caller and public container views do not own the snapshot's options.
	opts.Mounts[0].ReadOnly = false
	o.Mounts[0].ReadOnly = false
	o.WorkingDir = "/changed"
	_, err = e.RestoreSnapshot(t.Context(), snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(filepath.Join(root, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--network\nnone\n", "--memory\n262144\n", "--cpus\n1.50\n",
		"-w\n/testbed\n", "-v\n/fixture:/data:ro\n", "\n--\n" + snapshot.ImageTag + "\nsleep\n30\n",
	} {
		if !strings.Contains(string(argv), want) {
			t.Errorf("restore omitted %q from %q", want, argv)
		}
	}
	if strings.Count(string(argv), "\n--\n") != 1 {
		t.Fatalf("docker create did not delimit image once: %q", argv)
	}
}

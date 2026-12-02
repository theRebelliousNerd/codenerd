// Package python provides a general-purpose Python project environment.
// This is the base layer for working with any Python codebase in containers.
// SWE-bench, GitHub issues, and local debugging all use this foundation.
package python

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/tactile"
)

// =============================================================================
// PYTHON PROJECT ENVIRONMENT - General Purpose
// =============================================================================
// Manages containerized Python development environments for ANY Python project:
// - Django, Flask, FastAPI web applications
// - Data science / ML projects
// - CLI tools and libraries
// - Test suites of any complexity
//
// This is NOT benchmark-specific - it's the foundation for real-world Python work.

// EnvironmentState tracks the state of a Python environment.
type EnvironmentState string

const (
	StateInitializing EnvironmentState = "initializing"
	StateCloning      EnvironmentState = "cloning"
	StateCheckout     EnvironmentState = "checkout"
	StateSetup        EnvironmentState = "setup"
	StateReady        EnvironmentState = "ready"
	StatePatchApplied EnvironmentState = "patch_applied"
	StateTesting      EnvironmentState = "testing"
	StateError        EnvironmentState = "error"
	StateComplete     EnvironmentState = "complete"
)

// EnvironmentConfig configures Python environment behavior.
type EnvironmentConfig struct {
	// Container settings
	BaseImage      string        `json:"base_image"`      // Docker image (e.g., python:3.10)
	PythonVersion  string        `json:"python_version"`  // e.g., "3.10"
	MemoryLimit    int64         `json:"memory_limit"`    // Bytes
	CPULimit       float64       `json:"cpu_limit"`       // CPUs
	NetworkEnabled bool          `json:"network_enabled"` // For pip install
	TestTimeout    time.Duration `json:"test_timeout"`    // Per-test timeout
	SetupTimeout   time.Duration `json:"setup_timeout"`   // Total setup timeout

	// Paths
	WorkspaceDir string `json:"workspace_dir"` // Inside container
	CacheDir     string `json:"cache_dir"`     // pip cache mount

	// Behavior
	EnableSnapshots    bool `json:"enable_snapshots"`
	SnapshotAfterSetup bool `json:"snapshot_after_setup"`
	PreserveOnFailure  bool `json:"preserve_on_failure"`
	Verbose            bool `json:"verbose"`
}

// DefaultConfig returns sensible defaults for most Python projects.
func DefaultConfig() EnvironmentConfig {
	return EnvironmentConfig{
		BaseImage:          "python:3.10-slim",
		PythonVersion:      "3.10",
		MemoryLimit:        4 * 1024 * 1024 * 1024, // 4GB
		CPULimit:           2.0,
		NetworkEnabled:     true, // Need network for pip
		TestTimeout:        5 * time.Minute,
		SetupTimeout:       15 * time.Minute,
		WorkspaceDir:       "/workspace",
		EnableSnapshots:    true,
		SnapshotAfterSetup: true,
		PreserveOnFailure:  true,
		Verbose:            false,
	}
}

// ProjectInfo describes a Python project to set up.
type ProjectInfo struct {
	Name       string   `json:"name"`        // Project name
	GitURL     string   `json:"git_url"`     // Git clone URL
	Commit     string   `json:"commit"`      // Specific commit to checkout (optional)
	Branch     string   `json:"branch"`      // Branch to checkout (optional)
	LocalPath  string   `json:"local_path"`  // Local path to mount (alternative to git)
	SetupSteps []string `json:"setup_steps"` // Custom setup commands (optional)
}

// RepoName extracts the repository name from the git URL.
func (p *ProjectInfo) RepoName() string {
	if p.Name != "" {
		return p.Name
	}
	// Extract from git URL: https://github.com/owner/repo.git -> repo
	url := p.GitURL
	url = strings.TrimSuffix(url, ".git")
	parts := strings.Split(url, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return "project"
}

// TestResult holds the result of running a single test.
type TestResult struct {
	TestName     string        `json:"test_name"`
	Passed       bool          `json:"passed"`
	Duration     time.Duration `json:"duration"`
	Output       string        `json:"output"`
	ErrorMessage string        `json:"error_message,omitempty"`
	ExitCode     int           `json:"exit_code"`
}

// Environment manages a containerized Python development environment.
type Environment struct {
	mu sync.RWMutex

	project   *ProjectInfo
	config    EnvironmentConfig
	executor  tactile.ContainerRuntime
	container *tactile.PersistentContainer

	state         EnvironmentState
	setupSnapshot *tactile.ContainerSnapshot
	lastError     error
	repoPath      string
	venvPath      string

	// Timing
	setupStarted   time.Time
	setupCompleted time.Time
}

// NewEnvironment creates a new Python project environment.
func NewEnvironment(
	project *ProjectInfo,
	config EnvironmentConfig,
	executor tactile.ContainerRuntime,
) *Environment {
	repoPath := config.WorkspaceDir + "/" + project.RepoName()
	return &Environment{
		project:  project,
		config:   config,
		executor: executor,
		state:    StateInitializing,
		repoPath: repoPath,
		venvPath: config.WorkspaceDir + "/venv",
	}
}

// =============================================================================
// STATE ACCESSORS
// =============================================================================

// State returns the current environment state.
func (e *Environment) State() EnvironmentState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.state
}

// Project returns the project info.
func (e *Environment) Project() *ProjectInfo {
	return e.project
}

// ContainerID returns the container ID (if created).
func (e *Environment) ContainerID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.container == nil {
		return ""
	}
	return e.container.ID
}

// RepoPath returns the path to the cloned repo inside the container.
func (e *Environment) RepoPath() string {
	return e.repoPath
}

// VenvPath returns the path to the virtual environment.
func (e *Environment) VenvPath() string {
	return e.venvPath
}

// GetError returns the last error.
func (e *Environment) GetError() error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.lastError
}

func (e *Environment) setState(state EnvironmentState) {
	e.mu.Lock()
	e.state = state
	e.mu.Unlock()
}

func (e *Environment) setError(err error) error {
	e.mu.Lock()
	e.lastError = err
	e.state = StateError
	e.mu.Unlock()
	return err
}

// =============================================================================
// LIFECYCLE METHODS
// =============================================================================

// Initialize creates the container and prepares the environment.
func (e *Environment) Initialize(ctx context.Context) error {
	logging.Tactile("Initializing Python environment for %s", e.project.RepoName())
	e.setupStarted = time.Now()

	// Determine Docker image
	image := e.config.BaseImage
	if image == "" {
		image = fmt.Sprintf("python:%s-slim", e.config.PythonVersion)
	}

	// Create container
	networkMode := "none"
	if e.config.NetworkEnabled {
		networkMode = "bridge"
	}

	opts := tactile.ContainerCreateOptions{
		Name:        fmt.Sprintf("nerd-python-%s-%d", e.project.RepoName(), time.Now().Unix()),
		Image:       image,
		WorkingDir:  e.config.WorkspaceDir,
		MemoryLimit: e.config.MemoryLimit,
		CPULimit:    e.config.CPULimit,
		NetworkMode: networkMode,
		Labels: map[string]string{
			"nerd.project": e.project.RepoName(),
			"nerd.type":    "python",
		},
	}

	container, err := e.executor.CreateContainer(ctx, opts)
	if err != nil {
		return e.setError(fmt.Errorf("failed to create container: %w", err))
	}
	if container == nil || container.ID == "" {
		return e.setError(fmt.Errorf("container runtime returned no created container"))
	}

	if err := e.executor.StartContainer(ctx, container.ID); err != nil {
		return e.rollbackContainerStart(ctx, container, fmt.Errorf("failed to start container: %w", err))
	}

	e.mu.Lock()
	e.container = container
	e.mu.Unlock()

	logging.Tactile("Container created and started: %s", shortID(container.ID))
	return nil
}

// Setup performs full environment setup: clone, checkout, venv, deps.
func (e *Environment) Setup(ctx context.Context) error {
	logging.Tactile("Setting up Python environment for %s", e.project.RepoName())

	// Clone repository (if git URL provided)
	if e.project.GitURL != "" {
		if err := e.CloneRepo(ctx); err != nil {
			return err
		}

		// Checkout specific commit/branch if specified
		if e.project.Commit != "" {
			if err := e.CheckoutCommit(ctx, e.project.Commit); err != nil {
				return err
			}
		} else if e.project.Branch != "" {
			if err := e.CheckoutBranch(ctx, e.project.Branch); err != nil {
				return err
			}
		}
	}

	// Set up virtual environment
	if err := e.SetupVirtualEnv(ctx); err != nil {
		return err
	}

	// Install dependencies
	if err := e.InstallDependencies(ctx); err != nil {
		return err
	}

	// Run custom setup steps if any
	for _, step := range e.project.SetupSteps {
		if _, err := e.ExecInVenv(ctx, step); err != nil {
			logging.TactileWarn("Custom setup step failed: %s - %v", step, err)
		}
	}

	e.setupCompleted = time.Now()
	e.setState(StateReady)

	// Create post-setup snapshot if enabled
	if e.config.EnableSnapshots && e.config.SnapshotAfterSetup {
		snapshot, err := e.executor.CreateSnapshot(ctx, e.container.ID, "post-setup")
		if err != nil {
			logging.TactileWarn("Failed to create setup snapshot: %v", err)
		} else {
			e.mu.Lock()
			e.setupSnapshot = snapshot
			e.mu.Unlock()
			logging.Tactile("Setup snapshot created: %s", snapshot.ImageTag)
		}
	}

	logging.Tactile("Python environment setup complete for %s (took %s)",
		e.project.RepoName(), e.setupCompleted.Sub(e.setupStarted).Round(time.Second))
	return nil
}

// Teardown removes the container and cleans up resources.
func (e *Environment) Teardown(ctx context.Context) error {
	logging.Tactile("Tearing down Python environment for %s", e.project.RepoName())

	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()

	if container == nil {
		return nil
	}

	// Remove container (force)
	if err := e.executor.RemoveContainer(ctx, container.ID, true); err != nil {
		return fmt.Errorf("failed to remove container: %w", err)
	}

	e.mu.Lock()
	e.container = nil
	e.state = StateComplete
	e.mu.Unlock()

	return nil
}

// Reset restores the environment to post-setup state.
func (e *Environment) Reset(ctx context.Context) error {
	e.mu.RLock()
	snapshot := e.setupSnapshot
	e.mu.RUnlock()

	if snapshot == nil {
		return fmt.Errorf("no setup snapshot available")
	}

	logging.Tactile("Resetting environment to post-setup state")
	return e.restore(ctx, snapshot.ID)
}

// Snapshot commits the environment's current container state under a name
// and returns the snapshot, so a later RestoreSnapshot can return to it.
func (e *Environment) Snapshot(ctx context.Context, name string) (*tactile.ContainerSnapshot, error) {
	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()
	if container == nil {
		return nil, fmt.Errorf("container not initialized")
	}
	snapshot, err := e.executor.CreateSnapshot(ctx, container.ID, name)
	if err != nil {
		return nil, fmt.Errorf("snapshot %q: %w", name, err)
	}
	return snapshot, nil
}

// RestoreSnapshot replaces the environment's container with one started from
// the given snapshot.
func (e *Environment) RestoreSnapshot(ctx context.Context, snapshotID string) error {
	return e.restore(ctx, snapshotID)
}

func (e *Environment) restore(ctx context.Context, snapshotID string) error {
	e.mu.RLock()
	current := e.container
	e.mu.RUnlock()

	if current != nil {
		if err := e.executor.StopContainer(ctx, current.ID, 10*time.Second); err != nil {
			logging.TactileWarn("Failed to stop container during restore: %v", err)
		}
		if err := e.executor.RemoveContainer(ctx, current.ID, true); err != nil {
			return fmt.Errorf("failed to remove container during restore: %w", err)
		}
		e.mu.Lock()
		if e.container == current {
			e.container = nil
		}
		e.mu.Unlock()
	}

	newContainer, err := e.executor.RestoreSnapshot(ctx, snapshotID)
	if err != nil {
		return e.setError(fmt.Errorf("failed to restore from snapshot: %w", err))
	}
	if newContainer == nil || newContainer.ID == "" {
		return e.setError(fmt.Errorf("container runtime returned no restored container"))
	}
	if err := e.executor.StartContainer(ctx, newContainer.ID); err != nil {
		return e.rollbackContainerStart(ctx, newContainer, fmt.Errorf("failed to start restored container: %w", err))
	}

	e.mu.Lock()
	e.container = newContainer
	e.state = StateReady
	e.mu.Unlock()

	logging.Tactile("Environment restored from snapshot %s", shortID(snapshotID))
	return nil
}

// rollbackContainerStart retires a container already created by the runtime.
// A canceled startup does not cancel cleanup. Failed cleanup keeps the handle
// discoverable by Teardown and returns both errors.
func (e *Environment) rollbackContainerStart(ctx context.Context, container *tactile.PersistentContainer, startErr error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := e.executor.RemoveContainer(cleanup, container.ID, true); err != nil {
		e.mu.Lock()
		e.container = container
		e.mu.Unlock()
		return e.setError(errors.Join(startErr, fmt.Errorf("remove unstarted container %s: %w", container.ID, err)))
	}
	return e.setError(startErr)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// =============================================================================
// REPOSITORY OPERATIONS
// =============================================================================

// CloneRepo clones the repository into the container.
func (e *Environment) CloneRepo(ctx context.Context) error {
	e.setState(StateCloning)
	logging.Tactile("Cloning repository: %s", e.project.GitURL)

	// Create workspace directory
	_, err := e.Exec(ctx, "mkdir", []string{"-p", e.config.WorkspaceDir})
	if err != nil {
		e.setError(fmt.Errorf("failed to create workspace: %w", err))
		return e.lastError
	}

	// Clone repository
	result, err := e.execWithTimeout(ctx, e.config.SetupTimeout,
		"git", "clone", "--depth", "1000", e.project.GitURL, e.repoPath)
	if err != nil {
		e.setError(fmt.Errorf("failed to clone repository: %w", err))
		return e.lastError
	}
	if result.ExitCode != 0 {
		e.setError(fmt.Errorf("git clone failed: %s", result.Stderr))
		return e.lastError
	}

	logging.Tactile("Repository cloned to %s", e.repoPath)
	return nil
}

// CheckoutCommit checks out a specific commit.
func (e *Environment) CheckoutCommit(ctx context.Context, commit string) error {
	e.setState(StateCheckout)
	logging.Tactile("Checking out commit: %s", commit)

	// Fetch the specific commit if needed
	_, _ = e.execInRepo(ctx, 2*time.Minute, "git", "fetch", "origin", commit)

	// Checkout the commit
	result, err := e.execInRepo(ctx, 1*time.Minute, "git", "checkout", commit)
	if err != nil {
		e.setError(fmt.Errorf("failed to checkout: %w", err))
		return e.lastError
	}
	if result.ExitCode != 0 {
		e.setError(fmt.Errorf("git checkout failed: %s", result.Stderr))
		return e.lastError
	}

	logging.Tactile("Checked out commit: %s", commit[:min(12, len(commit))])
	return nil
}

// CheckoutBranch checks out a specific branch.
func (e *Environment) CheckoutBranch(ctx context.Context, branch string) error {
	e.setState(StateCheckout)
	logging.Tactile("Checking out branch: %s", branch)

	result, err := e.execInRepo(ctx, 1*time.Minute, "git", "checkout", branch)
	if err != nil {
		e.setError(fmt.Errorf("failed to checkout branch: %w", err))
		return e.lastError
	}
	if result.ExitCode != 0 {
		e.setError(fmt.Errorf("git checkout failed: %s", result.Stderr))
		return e.lastError
	}

	logging.Tactile("Checked out branch: %s", branch)
	return nil
}

// =============================================================================
// ENVIRONMENT SETUP
// =============================================================================

// SetupVirtualEnv creates a Python virtual environment.
func (e *Environment) SetupVirtualEnv(ctx context.Context) error {
	e.setState(StateSetup)
	logging.Tactile("Setting up virtual environment")

	// Create venv
	result, err := e.Exec(ctx, "python", []string{"-m", "venv", e.venvPath})
	if err != nil {
		e.setError(fmt.Errorf("failed to create venv: %w", err))
		return e.lastError
	}
	if result.ExitCode != 0 {
		e.setError(fmt.Errorf("venv creation failed: %s", result.Stderr))
		return e.lastError
	}

	// Upgrade pip
	_, _ = e.ExecInVenv(ctx, "pip install --upgrade pip setuptools wheel")

	logging.Tactile("Virtual environment created at %s", e.venvPath)
	return nil
}

// InstallDependencies installs project dependencies.
func (e *Environment) InstallDependencies(ctx context.Context) error {
	logging.Tactile("Installing dependencies for %s", e.project.RepoName())

	// Try different dependency files in order
	depFiles := []struct {
		file    string
		command string
	}{
		{"pyproject.toml", "pip install -e .[dev,test]"},
		{"setup.py", "pip install -e .[dev,test]"},
		{"requirements.txt", "pip install -r requirements.txt"},
		{"requirements-dev.txt", "pip install -r requirements-dev.txt"},
		{"requirements-test.txt", "pip install -r requirements-test.txt"},
	}

	for _, dep := range depFiles {
		// Check if file exists
		checkResult, _ := e.execInRepo(ctx, 10*time.Second, "test", "-f", dep.file)
		if checkResult != nil && checkResult.ExitCode == 0 {
			logging.Tactile("Installing from %s", dep.file)

			// Install with timeout
			result, err := e.execInRepoVenv(ctx, e.config.SetupTimeout, dep.command)
			if err != nil {
				logging.TactileWarn("Install command failed: %v", err)
				continue
			}
			if result.ExitCode != 0 {
				logging.TactileWarn("Install exited non-zero: %s", result.Stderr)
				continue
			}

			logging.Tactile("Dependencies installed successfully")
			return nil
		}
	}

	// Fallback: try installing the package directly
	logging.Tactile("Attempting fallback: pip install -e .")
	result, err := e.execInRepoVenv(ctx, e.config.SetupTimeout, "pip install -e .")
	if err != nil || result.ExitCode != 0 {
		logging.TactileWarn("Fallback install failed, continuing anyway")
	}

	return nil
}

// =============================================================================
// PATCH OPERATIONS
// =============================================================================

// ApplyPatch applies a unified diff patch to the repository.
func (e *Environment) ApplyPatch(ctx context.Context, patch string) error {
	logging.Tactile("Applying patch (%d bytes)", len(patch))

	// Write patch to temp file
	patchPath := "/tmp/model.patch"
	writeResult, err := e.Exec(ctx, "sh", []string{"-c", "printf \"%s\" \"$1\" > \"$0\"", patchPath, patch})
	if err := requireSuccessfulExit(ctx, writeResult, err); err != nil {
		return e.setError(fmt.Errorf("failed to write patch file: %w", err))
	}

	// Apply patch
	result, err := e.execInRepo(ctx, 1*time.Minute, "git", "apply", "--verbose", patchPath)
	if err := requireSuccessfulExit(ctx, result, err); err != nil {
		return e.setError(fmt.Errorf("failed to apply patch: %w", err))
	}

	e.setState(StatePatchApplied)
	logging.Tactile("Patch applied successfully")
	return nil
}

// RevertChanges reverts any uncommitted changes.
func (e *Environment) RevertChanges(ctx context.Context) error {
	logging.Tactile("Reverting changes")

	result, err := e.execInRepo(ctx, 1*time.Minute, "git", "checkout", "--", ".")
	if err := requireSuccessfulExit(ctx, result, err); err != nil {
		return fmt.Errorf("failed to revert: %w", err)
	}

	e.setState(StateReady)
	return nil
}

// GetDiff returns the current diff in the repository.
func (e *Environment) GetDiff(ctx context.Context) (string, error) {
	result, err := e.execInRepo(ctx, 30*time.Second, "git", "diff")
	if err := requireSuccessfulExit(ctx, result, err); err != nil {
		return "", err
	}
	return result.Stdout, nil
}

// requireSuccessfulExit validates the runtime envelope before treating a
// state-changing container command as completed.
func requireSuccessfulExit(ctx context.Context, result *tactile.ExecutionResult, err error) error {
	switch {
	case err != nil:
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case result == nil:
		return fmt.Errorf("container runtime returned no result")
	case result.Killed:
		return fmt.Errorf("container command stopped: %s", result.KillReason)
	case !result.Success || result.ExitCode < 0:
		return fmt.Errorf("container command produced no exit verdict: %s", result.Error)
	case result.ExitCode != 0:
		return fmt.Errorf("container command exited %d: %s", result.ExitCode, result.Output())
	default:
		return nil
	}
}

// =============================================================================
// TEST EXECUTION
// =============================================================================

const pytestLauncher = `import os
import sys
virtualenv_bin = os.path.dirname(sys.executable)
os.environ["PATH"] = virtualenv_bin + os.pathsep + os.environ.get("PATH", "")
pytest_arguments = ["-xvs", *sys.argv[1:]]
if os.name == "nt":
    import runpy
    sys.argv = ["pytest", *pytest_arguments]
    runpy.run_module("pytest", run_name="__main__", alter_sys=True)
else:
    os.execv(sys.executable, [sys.executable, "-m", "pytest", *pytest_arguments])
`

// RunPytest runs pytest with the given arguments.
func (e *Environment) RunPytest(ctx context.Context, args ...string) (*TestResult, error) {
	logging.Tactile("Running pytest: %v", args)
	e.setState(StateTesting)

	startTime := time.Now()

	pytestArgs := append([]string{"-c", pytestLauncher}, args...)
	result, err := e.execInRepo(ctx, e.config.TestTimeout, e.venvPath+"/bin/python", pytestArgs...)

	duration := time.Since(startTime)

	testResult := &TestResult{
		TestName: strings.Join(args, " "),
		Duration: duration,
	}

	testResult.ExitCode = -1
	if result != nil {
		testResult.Output = result.Combined
	}
	switch {
	case err != nil:
		testResult.ErrorMessage = err.Error()
	case ctx.Err() != nil:
		testResult.ErrorMessage = ctx.Err().Error()
	case result == nil:
		testResult.ErrorMessage = "pytest runtime returned no result"
	case result.Killed:
		testResult.ErrorMessage = result.KillReason
		if testResult.ErrorMessage == "" {
			testResult.ErrorMessage = "pytest execution was killed"
		}
	case !result.Success:
		testResult.ErrorMessage = result.Error
		if testResult.ErrorMessage == "" {
			testResult.ErrorMessage = "pytest could not execute"
		}
	default:
		testResult.ExitCode = result.ExitCode
	}
	if testResult.ExitCode < 0 && testResult.ErrorMessage == "" {
		testResult.ErrorMessage = "pytest returned no exit verdict"
	}
	if testResult.ErrorMessage != "" {
		return testResult, nil
	}

	testResult.Passed = result.ExitCode == 0

	if !testResult.Passed {
		testResult.ErrorMessage = extractPytestError(result.Combined)
	}

	logging.Tactile("Test completed: passed=%v, duration=%s", testResult.Passed, duration.Round(time.Millisecond))
	return testResult, nil
}

// RunTest runs a single test and returns the result.
func (e *Environment) RunTest(ctx context.Context, testName string) (*TestResult, error) {
	return e.RunPytest(ctx, testName)
}

// RunTests runs tests in order. A runtime interruption returns the results
// collected so far, including the test that produced no exit verdict.
func (e *Environment) RunTests(ctx context.Context, testNames []string) (map[string]*TestResult, error) {
	results := make(map[string]*TestResult)

	for _, testName := range testNames {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		result, err := e.RunTest(ctx, testName)
		if err != nil {
			return results, err
		}
		results[testName] = result
		if result.ExitCode < 0 {
			if err := ctx.Err(); err != nil {
				return results, err
			}
			return results, fmt.Errorf("pytest %q produced no exit verdict: %s", testName, result.ErrorMessage)
		}
	}

	return results, nil
}

// RunAllTests runs all tests in the project.
func (e *Environment) RunAllTests(ctx context.Context) (*TestResult, error) {
	return e.RunPytest(ctx)
}

// =============================================================================
// COMMAND EXECUTION
// =============================================================================

// Exec executes a command in the container.
func (e *Environment) Exec(ctx context.Context, binary string, args []string) (*tactile.ExecutionResult, error) {
	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()

	if container == nil {
		return nil, fmt.Errorf("container not initialized")
	}

	return e.executor.ExecInContainer(ctx, tactile.ContainerExecOptions{
		ContainerID: container.ID,
		Binary:      binary,
		Arguments:   args,
		WorkingDir:  e.config.WorkspaceDir,
		Timeout:     2 * time.Minute,
	})
}

// ExecInVenv executes a command using the venv's Python.
func (e *Environment) ExecInVenv(ctx context.Context, command string) (*tactile.ExecutionResult, error) {
	venvBin := e.venvPath + "/bin"
	fullCommand := fmt.Sprintf("PATH=%s:$PATH %s", venvBin, command)

	return e.Exec(ctx, "sh", []string{"-c", fullCommand})
}

// ExecInRepo executes a command in the repository directory.
func (e *Environment) ExecInRepo(ctx context.Context, command string) (*tactile.ExecutionResult, error) {
	return e.execInRepoVenv(ctx, 2*time.Minute, command)
}

func (e *Environment) execWithTimeout(ctx context.Context, timeout time.Duration, binary string, args ...string) (*tactile.ExecutionResult, error) {
	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()

	if container == nil {
		return nil, fmt.Errorf("container not initialized")
	}

	return e.executor.ExecInContainer(ctx, tactile.ContainerExecOptions{
		ContainerID: container.ID,
		Binary:      binary,
		Arguments:   args,
		WorkingDir:  e.config.WorkspaceDir,
		Timeout:     timeout,
	})
}

func (e *Environment) execInRepo(ctx context.Context, timeout time.Duration, binary string, args ...string) (*tactile.ExecutionResult, error) {
	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()

	if container == nil {
		return nil, fmt.Errorf("container not initialized")
	}

	return e.executor.ExecInContainer(ctx, tactile.ContainerExecOptions{
		ContainerID: container.ID,
		Binary:      binary,
		Arguments:   args,
		WorkingDir:  e.repoPath,
		Timeout:     timeout,
	})
}

func (e *Environment) execInRepoVenv(ctx context.Context, timeout time.Duration, command string) (*tactile.ExecutionResult, error) {
	e.mu.RLock()
	container := e.container
	e.mu.RUnlock()

	if container == nil {
		return nil, fmt.Errorf("container not initialized")
	}

	venvBin := e.venvPath + "/bin"
	fullCommand := fmt.Sprintf("PATH=%s:$PATH %s", venvBin, command)

	return e.executor.ExecInContainer(ctx, tactile.ContainerExecOptions{
		ContainerID: container.ID,
		Binary:      "sh",
		Arguments:   []string{"-c", fullCommand},
		WorkingDir:  e.repoPath,
		Timeout:     timeout,
	})
}

// extractPytestError extracts a concise error message from pytest output.
func extractPytestError(output string) string {
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.Contains(line, "AssertionError") ||
			strings.Contains(line, "Error:") ||
			strings.Contains(line, "FAILED") {
			return strings.TrimSpace(line)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSpace(lines[i])
		}
	}
	return "unknown error"
}

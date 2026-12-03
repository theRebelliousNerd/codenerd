//go:build windows

package browser

// Process-tree inspection is adapted from BrowserNERD's Apache-2.0 reaper.
// Native handles replace shell termination and retain the inspected identity.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unsafe"

	"codenerd/internal/config"
	"golang.org/x/sys/windows"
)

type windowsProcessQuerier struct {
	policy       config.BrowserReaperConfig
	processTable func() ([]ProcessInfo, error)
	openProcess  func(access uint32, inherit bool, pid uint32) (windows.Handle, error)
}

func newProcessQuerier(policy config.BrowserReaperConfig) ProcessQuerier {
	return &windowsProcessQuerier{
		policy:       policy,
		processTable: windowsProcessTable,
		openProcess:  windows.OpenProcess,
	}
}

// Send fixed code on stdin so Windows PowerShell does not have to interpret
// nested script quotes from its native command line. Emit an explicit array
// even when CIM found no Chrome processes, and no process data on failure.
const chromeProcessQueryScript = `$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
try {
    $filter = "Name = 'chrome.exe' or Name = 'chromium.exe' or Name = 'chrome-headless-shell.exe'"
    $processes = @(Get-CimInstance -ClassName Win32_Process -Filter $filter | Select-Object ProcessId, ParentProcessId, CommandLine)
    [Console]::WriteLine((ConvertTo-Json -InputObject $processes -Compress))
    exit 0
} catch {
    [Console]::Error.WriteLine($_.FullyQualifiedErrorId)
    exit 1
}

`

func (q *windowsProcessQuerier) QueryChromeProcesses(ctx context.Context) ([]ProcessInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, q.policy.Timeout())
	defer cancel()
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("locate Windows PowerShell for Chrome process inspection: %w", err)
	}
	exe := filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-Command", "-")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stdin = strings.NewReader(chromeProcessQueryScript)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if detail := chromeProcessQueryErrorDetail(exitErr.Stderr); detail != "" {
				err = fmt.Errorf("%w (%s)", err, detail)
			}
		}
		return nil, fmt.Errorf("inspect Chrome process command lines: %w", errors.Join(err, ctx.Err()))
	}
	return decodeChromeProcesses(out)
}

func chromeProcessQueryErrorDetail(stderr []byte) string {
	const maxBytes = 1024
	if len(stderr) > maxBytes {
		stderr = stderr[:maxBytes]
	}
	detail := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(string(stderr), ""))
	return strings.Join(strings.Fields(detail), " ")
}

func decodeChromeProcesses(out []byte) ([]ProcessInfo, error) {
	out = bytes.TrimSpace(bytes.TrimPrefix(out, []byte{0xef, 0xbb, 0xbf}))
	if len(out) == 0 || bytes.Equal(out, []byte("null")) {
		return nil, fmt.Errorf("Windows PowerShell returned no Chrome process snapshot")
	}
	var processes []ProcessInfo
	if out[0] == '[' {
		if err := json.Unmarshal(out, &processes); err != nil {
			return nil, fmt.Errorf("decode Chrome process array: %w", err)
		}
	} else {
		var process ProcessInfo
		if err := json.Unmarshal(out, &process); err != nil {
			return nil, fmt.Errorf("decode Chrome process: %w", err)
		}
		processes = append(processes, process)
	}
	for _, process := range processes {
		if process.PID <= 0 || process.PPID < 0 {
			return nil, fmt.Errorf("invalid Chrome process identity")
		}
	}
	return processes, nil
}

func (q *windowsProcessQuerier) IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		// Only a nonexistent PID proves death; access/query failures prove nothing.
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	return err != nil || status != windows.WAIT_OBJECT_0
}

func windowsProcessTable() ([]ProcessInfo, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("snapshot Windows process tree: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	err = windows.Process32First(snapshot, &entry)
	if err != nil {
		return nil, fmt.Errorf("read first Windows process: %w", err)
	}
	var processes []ProcessInfo
	for err == nil {
		processes = append(processes, ProcessInfo{PID: int(entry.ProcessID), PPID: int(entry.ParentProcessID)})
		err = windows.Process32Next(snapshot, &entry)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("enumerate Windows process tree: %w", err)
	}
	return processes, nil
}

func (q *windowsProcessQuerier) KillProcessTree(pid int) (result error) {
	self := os.Getpid()
	if pid <= 1 || pid == self {
		return fmt.Errorf("safety refusal: invalid process tree root %d", pid)
	}
	processes, err := q.processTable()
	if err != nil {
		return err
	}
	pids := descendantPIDs(pid, processes)
	// Open every handle before termination so later PID reuse cannot redirect
	// an individual kill. Stop new descendants by terminating the root first.
	type heldProcess struct {
		pid          int
		handle       windows.Handle
		terminateErr error
	}
	var held []heldProcess
	defer func() {
		for _, process := range held {
			if process.terminateErr != nil {
				result = errors.Join(result, fmt.Errorf("terminate Chrome process %d: %w", process.pid, process.terminateErr))
			}
			_ = windows.CloseHandle(process.handle)
		}
	}()
	for _, child := range pids {
		if child <= 1 || child == self {
			return fmt.Errorf("safety refusal: protected PID in Chrome tree")
		}
		handle, openErr := q.openProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(child))
		if errors.Is(openErr, windows.ERROR_INVALID_PARAMETER) {
			continue
		}
		if errors.Is(openErr, windows.ERROR_ACCESS_DENIED) {
			// Without a retained process handle, only absence from a complete,
			// fresh snapshot proves there is no process left at this PID.
			current, snapshotErr := q.processTable()
			switch {
			case snapshotErr != nil:
				openErr = errors.Join(openErr, fmt.Errorf("verify process absence after access denial: %w", snapshotErr))
			case !slices.ContainsFunc(current, func(process ProcessInfo) bool { return process.PID == self }):
				openErr = errors.Join(openErr, errors.New("fresh Windows process snapshot omits the current process"))
			case !slices.ContainsFunc(current, func(process ProcessInfo) bool { return process.PID == child }):
				continue
			}
		}
		if openErr != nil {
			return fmt.Errorf("open Chrome process %d: %w", child, openErr)
		}
		held = append(held, heldProcess{pid: child, handle: handle})
		if child == pid {
			var buffer [32768]uint16
			size := uint32(len(buffer))
			if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
				return fmt.Errorf("verify Chrome tree root: %w", err)
			}
			name := strings.ToLower(filepath.Base(windows.UTF16ToString(buffer[:size])))
			if name != "chrome.exe" && name != "chromium.exe" && name != "chrome-headless-shell.exe" {
				return fmt.Errorf("safety refusal: tree root is no longer Chrome")
			}
		}
	}
	for i := range held {
		process := &held[i]
		status, waitErr := windows.WaitForSingleObject(process.handle, 0)
		if waitErr == nil && status == windows.WAIT_OBJECT_0 {
			continue
		}
		process.terminateErr = windows.TerminateProcess(process.handle, 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), q.policy.Timeout())
	defer cancel()
	for i := range held {
		process := &held[i]
		var waitErr error
		process.terminateErr, waitErr = waitForChromeProcessExit(ctx, process.handle, q.policy.PollInterval(), process.terminateErr)
		if errors.Is(waitErr, context.DeadlineExceeded) {
			return errors.Join(result, fmt.Errorf("Chrome tree did not exit: %w", waitErr))
		}
		if waitErr != nil {
			result = errors.Join(result, fmt.Errorf("wait for Chrome process %d: %w", process.pid, waitErr))
		}
	}
	return result
}

// TerminateProcess can report access denied during process exit. Ignore
// that error only when the final wait proves the same retained handle has
// signaled. Preserve other termination errors and every failed wait.
func waitForChromeProcessExit(ctx context.Context, handle windows.Handle, interval time.Duration, terminateErr error) (error, error) {
	for {
		status, waitErr := windows.WaitForSingleObject(handle, 0)
		if waitErr != nil {
			return terminateErr, waitErr
		}
		if status == windows.WAIT_OBJECT_0 {
			if errors.Is(terminateErr, windows.ERROR_ACCESS_DENIED) {
				terminateErr = nil
			}
			return terminateErr, nil
		}
		if err := waitProcessPoll(ctx, interval); err != nil {
			return terminateErr, err
		}
	}
}

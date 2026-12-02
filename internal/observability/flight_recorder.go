package observability

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime/metrics"
	"runtime/trace"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"codenerd/internal/logging"
)

// flightMu guards the package-level flight recorder. The Go runtime
// itself allows only one active FlightRecorder per process today, so the
// singleton design mirrors that constraint.
//
// flightWatchdogStop is the stop channel for the memory watchdog that
// belongs to the currently-active recorder generation. It is closed (and
// niled) by stopFlightLocked so the watchdog goroutine exits promptly and
// so a watchdog can prove it is stopping *its own* generation and not a
// later Start's. nil means no watchdog is running.
var (
	flightMu           sync.Mutex
	flight             *trace.FlightRecorder
	flightWatchdogStop chan struct{}
	// flightDumpSeq disambiguates multiple dumps from this process.
	flightDumpSeq atomic.Uint64
)

// memClassOther is the runtime/metrics path where the execution tracer's
// region memory (stack/string interning tables, generation backlog, and
// the ring buffer itself) is accounted. Watching its growth is how the
// recorder detects the runaway allocation that ends in the runtime's
// fatal `throw("traceRegion: out of memory")`.
const memClassOther = "/memory/classes/other:bytes"

// Watchdog tunables. These are package vars (not consts) so tests can
// drive the guard deterministically with a tiny cap / short interval.
//
//   - flightWatchdogInterval: how often the watchdog samples trace memory.
//     The failure mode is gradual, GB-scale growth, so a 2 s cadence
//     reacts with enormous margin while costing a single cheap
//     metrics.Read per tick (no stop-the-world).
//   - flightWatchdogGrowthCap: the floor on how much trace-attributed
//     memory may grow past its at-Start baseline before the recorder is
//     auto-stopped. The effective cap scales up with the ring size so a
//     deliberately large ring does not false-trip (see StartFlightRecorder).
var (
	flightWatchdogInterval         = 2 * time.Second
	flightWatchdogGrowthCap uint64 = 256 << 20 // 256 MiB
)

// StartFlightRecorder begins a process-wide ring-buffer trace using
// runtime/trace.FlightRecorder (graduated in Go 1.25).
//
//   - sizeBytes is an upper bound on the in-memory ring window in bytes
//     (recommend 64 MiB). 0 selects the runtime default (~10 MiB).
//   - period is the lower bound on the age of events retained in the
//     window (recommend 30 s). 0 selects the runtime default (~seconds).
//
// Calling StartFlightRecorder twice is a no-op on the second call and
// returns nil; the existing recorder is preserved. The recorder is safe
// to leave running for the lifetime of the process — the runtime stops
// it automatically at exit, so callers do not have to invoke
// DumpFlightRecord or any Stop() to remain correct.
//
// A background memory watchdog is started alongside the recorder. The
// execution tracer keeps interning tables and generation buffers for the
// life of the trace; under heavy trace load (a long campaign spawning
// many subprocesses / goroutines with deep unique stacks) that memory can
// grow without bound until the runtime aborts the whole process with the
// unrecoverable fatal error `throw("traceRegion: out of memory")`. The
// watchdog samples the tracer's memory and stops the recorder before that
// point, degrading gracefully (tracing off) instead of crashing the host.
func StartFlightRecorder(sizeBytes int, period time.Duration) error {
	// Effective cap: the floor, but at least 4× the ring size so a large
	// configured ring (whose bytes also land in memClassOther) does not
	// immediately look like runaway growth.
	capBytes := flightWatchdogGrowthCap
	if r := uint64(sizeBytes) * 4; r > capBytes {
		capBytes = r
	}
	return startFlightRecorder(sizeBytes, period, capBytes, flightWatchdogInterval)
}

// startFlightRecorder is the internal entry point that makes the watchdog
// cap and cadence injectable so tests can exercise the guard
// deterministically without generating gigabytes of trace data. growthCap
// is honoured verbatim (a cap of 0 trips on any growth); the ring-size
// scaling is policy applied by the public StartFlightRecorder wrapper.
func startFlightRecorder(sizeBytes int, period time.Duration, growthCap uint64, interval time.Duration) error {
	flightMu.Lock()
	defer flightMu.Unlock()

	if flight != nil {
		// Already started; treat as success.
		return nil
	}

	cfg := trace.FlightRecorderConfig{}
	if sizeBytes > 0 {
		cfg.MaxBytes = uint64(sizeBytes)
	}
	if period > 0 {
		cfg.MinAge = period
	}

	// Baseline BEFORE Start so the delta the watchdog measures is
	// dominated by the tracer's own allocations rather than whatever the
	// process was already using.
	// Capture the source for this generation before launching its watchdog.
	// A later test/configuration change must not race with an older watchdog.
	sample := flightMemSample
	baseline := sample()

	fr := trace.NewFlightRecorder(cfg)
	if err := fr.Start(); err != nil {
		return fmt.Errorf("flight recorder start: %w", err)
	}
	flight = fr

	if interval > 0 {
		stopCh := make(chan struct{})
		flightWatchdogStop = stopCh
		go flightMemWatchdog(stopCh, baseline, growthCap, interval, sample)
	}

	logging.Get(logging.CategoryBoot).Info(
		"flight recorder started (max_bytes=%d min_age=%s mem_guard=%d)",
		sizeBytes, period, growthCap,
	)
	return nil
}

// otherMemoryBytes reads the current execution-tracer/other memory class.
// Returns 0 if the runtime does not report the metric as a uint64 (which
// would only happen on an unexpected toolchain change); a 0 baseline is
// safe — it just makes the watchdog slightly more eager.
func otherMemoryBytes() uint64 {
	s := []metrics.Sample{{Name: memClassOther}}
	metrics.Read(s)
	if s[0].Value.Kind() == metrics.KindUint64 {
		return s[0].Value.Uint64()
	}
	return 0
}

// flightMemSample is the watchdog's memory source, indirected through a
// package var so tests can drive the trip decision deterministically.
//
// Whether real goroutine churn grows this metric past a given guard depends on
// the Go toolchain's trace accounting, so a test that churns and waits is
// asserting a property of the runtime, not of the watchdog. Substituting the
// sampler lets the trip logic be tested for what it actually promises: stop the
// recorder once observed growth exceeds the cap.
var flightMemSample = otherMemoryBytes

// flightMemWatchdog stops the recorder once trace-attributed memory grows
// more than capBytes past its baseline. It samples on a ticker and exits
// when (a) its generation's stop channel is closed by StopFlightRecorder,
// or (b) it trips the cap and stops the recorder itself. The
// flightWatchdogStop == stopCh identity check ensures a watchdog only ever
// stops the exact recorder generation it was launched for, even across
// rapid stop/start cycles. Its sampler is captured by startFlightRecorder
// so it never reads a later generation's memory source.
func flightMemWatchdog(stopCh chan struct{}, baseline, capBytes uint64, interval time.Duration, sample func() uint64) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			cur := sample()
			var grew uint64
			if cur > baseline {
				grew = cur - baseline
			}
			if grew <= capBytes {
				continue
			}

			flightMu.Lock()
			if flightWatchdogStop == stopCh && flight != nil {
				logging.Get(logging.CategoryBoot).Warn(
					"flight recorder auto-stopped: trace memory grew %d bytes "+
						"(> %d guard); the execution tracer was about to exhaust "+
						"process memory. Disable it for heavy/long runs via "+
						"NERD_FLIGHTREC=0 or features.flight_recorder=false.",
					grew, capBytes,
				)
				stopFlightLocked()
			}
			flightMu.Unlock()
			return
		}
	}
}

// StopFlightRecorder ends the recording session if one is active. Safe
// to call even when no recorder was ever started; in that case it is a
// no-op. Returns nil on success or when there was nothing to stop.
//
// Most callers do not need to invoke this — the Go runtime will stop the
// recorder cleanly at process exit. It is exposed primarily for tests
// and for wiring into explicit shutdown hooks.
func StopFlightRecorder() error {
	flightMu.Lock()
	defer flightMu.Unlock()
	stopFlightLocked()
	return nil
}

// stopFlightLocked stops the active recorder and tears down its watchdog.
// Callers MUST hold flightMu. Safe to call when nothing is active (no-op),
// which is what makes StopFlightRecorder idempotent and prevents a
// double-close of the watchdog stop channel: the channel is only ever
// closed on the single transition from flight != nil to nil.
func stopFlightLocked() {
	if flight == nil {
		return
	}
	flight.Stop()
	flight = nil
	if flightWatchdogStop != nil {
		close(flightWatchdogStop)
		flightWatchdogStop = nil
	}
}

// FlightRecorderEnabled reports whether a flight recorder is currently
// active. Useful for diagnostics and for tests that want to assert state
// without poking at unexported globals.
func FlightRecorderEnabled() bool {
	flightMu.Lock()
	defer flightMu.Unlock()
	return flight != nil && flight.Enabled()
}

// DumpFlightRecord snapshots the active flight recorder's window into a
// timestamped file under <nerdDir>/.nerd/traces/. nerdDir should be the
// workspace root (NOT the .nerd directory itself); the function will
// create .nerd/traces/ underneath it as needed.
//
// Returns the absolute path of the written file, or an error if no
// recorder is active, if the directory cannot be created, or if the
// write fails. The recorder remains running after a successful dump.
func DumpFlightRecord(nerdDir string) (string, error) {
	flightMu.Lock()
	fr := flight
	enabled := fr != nil && fr.Enabled()
	flightMu.Unlock()

	if fr == nil {
		return "", fmt.Errorf("flight recorder not started")
	}
	if !enabled {
		return "", fmt.Errorf("flight recorder not enabled")
	}

	if nerdDir == "" {
		return "", fmt.Errorf("nerdDir must be non-empty")
	}

	workspace, err := filepath.Abs(nerdDir)
	if err != nil {
		return "", fmt.Errorf("resolve trace workspace: %w", err)
	}
	tracesDir := filepath.Join(workspace, ".nerd", "traces")
	if err := os.MkdirAll(tracesDir, 0o755); err != nil {
		return "", fmt.Errorf("create traces dir: %w", err)
	}

	// Stream to a private staging file. Even a large captured window needs
	// no second full-size heap buffer, and readers see only complete files.
	staging, err := os.CreateTemp(tracesDir, ".flight-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temporary flight trace: %w", err)
	}
	defer func() {
		_ = staging.Close()
		_ = os.Remove(staging.Name())
	}()
	writer := bufio.NewWriterSize(staging, 64<<10)

	flightMu.Lock()
	if flight != fr || !fr.Enabled() {
		flightMu.Unlock()
		return "", fmt.Errorf("flight recorder stopped before capture")
	}
	seq := flightDumpSeq.Add(1)
	filename := fmt.Sprintf("flight_%s_%010d_%020d.trace", time.Now().UTC().Format("20060102T150405.000000000Z"), os.Getpid(), seq)
	n, err := fr.WriteTo(writer)
	flightMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("flight recorder snapshot: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return "", fmt.Errorf("flush temporary flight trace: %w", err)
	}
	if err := staging.Chmod(0o644); err != nil {
		return "", fmt.Errorf("chmod temporary flight trace: %w", err)
	}
	if err := staging.Sync(); err != nil {
		return "", fmt.Errorf("sync temporary flight trace: %w", err)
	}
	if err := staging.Close(); err != nil {
		return "", fmt.Errorf("close temporary flight trace: %w", err)
	}
	path := filepath.Join(tracesDir, filename)
	if err := os.Rename(staging.Name(), path); err != nil {
		return "", fmt.Errorf("publish flight trace: %w", err)
	}

	logging.Get(logging.CategoryBoot).Info(
		"flight recorder dumped: path=%s bytes=%d", path, n,
	)
	pruneFlightTraces(tracesDir, maxFlightTraces)
	return path, nil
}

// maxFlightTraces bounds how many dumps .nerd/traces keeps. Each dump is up to
// the ring size (64 MiB in production), and until /flightrec existed the only
// writer was a panic; an on-demand command makes an unbounded directory a
// matter of time.
const maxFlightTraces = 10

// pruneFlightTraces deletes the oldest flight_*.trace files in dir beyond keep.
// Names sort chronologically (UTC timestamp, then per-process sequence), so the
// lexical order is the age order. Best-effort: a file that cannot be removed is
// logged and left.
func pruneFlightTraces(dir string, keep int) {
	matches, err := filepath.Glob(filepath.Join(dir, "flight_*.trace"))
	if err != nil || len(matches) <= keep {
		return
	}
	sort.Strings(matches)
	for _, old := range matches[:len(matches)-keep] {
		if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
			logging.Get(logging.CategoryBoot).Warn("flight recorder: could not prune %s: %v", old, err)
		}
	}
}

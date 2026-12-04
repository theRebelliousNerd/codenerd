package world

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"codeberg.org/TauCeti/mangle-go/factstore"

	"codenerd/internal/core"
	"codenerd/internal/logging"
	"codenerd/internal/store"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"
)

// DeepResult describes a deep (Cartographer) scan.
type DeepResult struct {
	NewFacts     []core.Fact
	RetractFacts []core.Fact
	FilesParsed  int
	Duration     time.Duration
	corruptPrior bool
	publications map[string]store.DeepPublication
	acknowledge  map[string]string
}

// EnsureDeepFactsInRoot ensures deep world facts for paths under root.
// paths may be absolute or already canonical; both produce the same facts and
// the same deep-cache keys.
func EnsureDeepFactsInRoot(ctx context.Context, root string, paths []string, db *store.LocalStore, workers int) (*DeepResult, error) {
	return ensureDeepFactsInRoot(ctx, root, paths, db, workers, readDeepSource)
}

func ensureDeepFactsInRoot(ctx context.Context, root string, paths []string, db *store.LocalStore, workers int, readSource deepSourceReader) (*DeepResult, error) {
	start := time.Now()
	if db != nil {
		defer db.LockDeepProjection()()
	}
	root = workspaceRootOrCwd(root)
	canonical, canonicalErr := tools.CanonicalWorkspaceRoot(root)
	if canonicalErr != nil {
		return nil, canonicalErr
	}
	root = canonical
	// Resolve every supplied identity before launching workers. An absolute
	// symlink/Windows short-name alias must label facts like the fast scan.
	resolved := make([]string, 0, len(paths))
	for _, path := range paths {
		abs, err := tools.ResolveWorkspacePath(ctx, root, path)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, abs)
	}
	paths = resolved
	seen := make(map[string]bool, len(paths))

	if workers <= 0 {
		workers = max(min(runtime.NumCPU(), 8), 2)
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	gens := &dirGenSnapshot{}

	loadFacts := make([]core.Fact, 0)
	retractFacts := make([]core.Fact, 0)
	parsed := 0
	corruptPrior := false
	var pending, journal []store.FileUpdates
	var cacheReadErrors []error
	publications := make(map[string]store.DeepPublication)
	acknowledge := make(map[string]string)
	queueCacheWrite := func(path, fingerprint string, facts []core.Fact, prior []store.WorldFactInput, priorCorrupt bool) {
		inputs := make([]store.WorldFactInput, 0, len(facts))
		for _, f := range facts {
			inputs = append(inputs, store.WorldFactInput{Predicate: f.Predicate, Args: f.Args})
		}
		generation := rand.Text()
		outputFingerprint := fingerprint
		if len(facts) == 0 {
			outputFingerprint = ""
		}
		mu.Lock()
		pending = append(pending, store.FileUpdates{
			Meta:  store.WorldFileMeta{Path: path, Fingerprint: fingerprint},
			Facts: inputs,
		})
		journal = append(journal, store.DeepRetractionUpdate(path, generation, prior, priorCorrupt))
		publications[path] = store.DeepPublication{Generation: generation, Fingerprint: outputFingerprint}
		if len(prior) != 0 || priorCorrupt {
			acknowledge[path] = generation
		}
		mu.Unlock()
	}

	for _, p := range paths {
		if !IsDeepMappablePath(p) {
			continue
		}
		canonical := types.CanonicalPath(root, p)
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		fsPath := types.ResolveWorkspacePath(root, canonical)
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			info, err := os.Stat(fsPath)
			if err != nil {
				return
			}
			cur := stampFromInfo(fsPath, info, gens.of(filepath.Dir(fsPath)))

			// Load cached deep facts for retraction and/or reuse.
			var cachedFacts []core.Fact
			cachedFp := ""
			var replay []store.WorldFactInput
			var incompletePrior bool
			if db != nil {
				oldInputs, oldFp, loadErr := db.LoadWorldFactsForFile(canonical, "deep")
				missingPrior := errors.Is(loadErr, store.ErrCorruptWorldCache)
				if loadErr != nil && !missingPrior {
					mu.Lock()
					cacheReadErrors = append(cacheReadErrors, fmt.Errorf("load deep cache for %s: %w", canonical, loadErr))
					mu.Unlock()
					return
				}
				unpublished, generation, unknownEarlier, readErr := db.LoadDeepRetractions(canonical)
				if readErr != nil {
					mu.Lock()
					cacheReadErrors = append(cacheReadErrors, fmt.Errorf("load deep retirement journal for %s: %w", canonical, readErr))
					mu.Unlock()
					return
				}
				incompletePrior = missingPrior || unknownEarlier
				replay = append(unpublished, oldInputs...)
				cachedFp = oldFp
				for _, in := range oldInputs {
					cachedFacts = append(cachedFacts, core.Fact{Predicate: in.Predicate, Args: in.Args})
				}
				mu.Lock()
				corruptPrior = corruptPrior || incompletePrior
				for _, in := range replay {
					retractFacts = append(retractFacts, core.Fact{Predicate: in.Predicate, Args: in.Args})
				}
				publications[canonical] = store.DeepPublication{Generation: generation, Fingerprint: oldFp}
				if len(unpublished) != 0 || unknownEarlier {
					acknowledge[canonical] = generation
				}
				mu.Unlock()
			}

			lang := codemodel.LanguageOf(canonical)
			if limit := codemodel.NamedDeclarationByteLimit(lang); limit > 0 && (tools.IsSecretPath(canonical) || info.Size() > limit) {
				if db != nil && (len(replay) != 0 || incompletePrior) {
					queueCacheWrite(canonical, "", nil, replay, incompletePrior)
				}
				return
			}
			compiled := codemodel.IsDeclarationOnlyLang(lang)
			projectionStamp := deepProjectionStamp(lang)
			stampText, currentProjection := strings.CutPrefix(cachedFp, projectionStamp)
			if !currentProjection {
				stampText = ""
			}
			stored, _ := parseContentFingerprint(stampText)
			reloadPrior := func() {
				mu.Lock()
				loadFacts = append(loadFacts, cachedFacts...)
				mu.Unlock()
			}
			if stored.trusts(cur, time.Now().UnixNano()) {
				reloadPrior()
				return
			}

			source, observed, err := readSource(fsPath, info, cur)
			if err != nil {
				// A failed observation cannot retract the last known rows.
				reloadPrior()
				return
			}
			hash := hashObservedBytes(source)
			fp := projectionStamp + formatContentFingerprint(observed, hash)
			if len(cachedFacts) > 0 && hash == stored.hash {
				// An equal hash reuses the parse; refresh trusted metadata if the
				// observation still describes the bytes we just read.
				if db != nil && fp != cachedFp {
					queueCacheWrite(canonical, fp, cachedFacts, replay, incompletePrior)
				}
				reloadPrior()
				return
			}

			c := NewCartographer()
			defer c.Close()
			deepFacts, parseErr := c.mapFileSnapshot(fsPath, canonical, source)
			if parseErr != nil {
				reloadPrior()
				return
			}
			if !compiled && len(deepFacts) == 0 && len(cachedFacts) == 0 {
				return
			}

			mu.Lock()
			parsed++
			mu.Unlock()
			if db != nil {
				queueCacheWrite(canonical, fp, deepFacts, replay, incompletePrior)
			}

			mu.Lock()
			loadFacts = append(loadFacts, deepFacts...)
			mu.Unlock()
		})
	}

	wg.Wait()
	if err := errors.Join(cacheReadErrors...); err != nil {
		return nil, err
	}
	if db != nil {
		if err := db.StageDeepWorldFacts(pending, journal); err != nil {
			return nil, fmt.Errorf("persist deep cache: %w", err)
		}
	}
	logging.WorldDebug("Deep scan complete: parsed=%d facts=%d duration=%v", parsed, len(loadFacts), time.Since(start))

	return &DeepResult{
		NewFacts:     loadFacts,
		RetractFacts: retractFacts,
		FilesParsed:  parsed,
		Duration:     time.Since(start),
		corruptPrior: corruptPrior,
		publications: publications,
		acknowledge:  acknowledge,
	}, nil
}

type deepSourceReader func(string, os.FileInfo, contentStamp) ([]byte, contentStamp, error)

// readDeepSource reads a single open handle. If the handle and pathname
// observations disagree, its hash still identifies the parser input, but
// that fingerprint cannot take a metadata-only cache hit on the next scan.
func readDeepSource(path string, initial os.FileInfo, stamp contentStamp) ([]byte, contentStamp, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, stamp, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, stamp, err
	}
	matchedReadID := !stamp.genOK || deepReadHandleMatches(f, stamp.readID)
	var source []byte
	if codemodel.LanguageOf(path) == codemodel.LangOpenAPI {
		source, err = readBoundedOpenAPI(f, opened)
	} else {
		source, err = readDeepBytes(f, opened.Size())
	}
	if err != nil {
		return nil, stamp, err
	}
	observed := deepSourceStamp(path, initial, opened, len(source), stamp)
	if !matchedReadID {
		observed.genOK = false
	}
	return source, observed, nil
}

// readDeepBytes reserves one extra byte so a stable regular file fits in
// one allocation and growth or shrinkage still reads through EOF.
func readDeepBytes(r io.Reader, size int64) ([]byte, error) {
	if size < 0 || size >= int64(^uint(0)>>1) {
		return io.ReadAll(r)
	}
	buf := make([]byte, int(size)+1)
	n, err := io.ReadFull(r, buf)
	switch err {
	case io.EOF, io.ErrUnexpectedEOF:
		return buf[:n], nil
	case nil:
		tail, err := io.ReadAll(r)
		return append(buf, tail...), err
	default:
		return nil, err
	}
}

func deepSourceStamp(path string, initial, opened os.FileInfo, size int, stamp contentStamp) contentStamp {
	final, err := os.Stat(path)
	if err != nil || !os.SameFile(initial, opened) || !os.SameFile(opened, final) ||
		opened.Size() != initial.Size() || !opened.ModTime().Equal(initial.ModTime()) ||
		int64(size) != initial.Size() || stamp != stampFromInfo(path, final, nil) {
		stamp.genOK = false
	}
	return stamp
}

// ApplyDeepResult publishes a prepared cache generation to the kernel and
// then acknowledges its pending retractions. Cache staging and live apply
// are independent commit points. A failed live operation leaves the exact
// retractions available for retry, including after the store is reopened.
func ApplyDeepResult(kernel types.Kernel, db *store.LocalStore, result *DeepResult) error {
	if db != nil {
		defer db.LockDeepProjection()()
		if err := db.VerifyDeepPublication(result.publications); err != nil {
			return err
		}
	}
	if err := recoverDeepRetractions(kernel, db, result); err != nil {
		return err
	}
	if err := publishDeepFacts(kernel, result); err != nil {
		return err
	}
	if db != nil {
		if err := db.AcknowledgeDeepPublication(result.acknowledge); err != nil {
			return fmt.Errorf("acknowledge deep cache after publishing live facts: %w", err)
		}
	}
	return nil
}

func publishDeepFacts(kernel types.Kernel, result *DeepResult) error {
	if len(result.RetractFacts) == 0 && len(result.NewFacts) == 0 {
		return nil
	}
	if transactor, ok := types.TransactorOf(kernel); ok {
		tx := transactor.Transaction()
		for _, fact := range result.RetractFacts {
			tx.RetractExactFact(fact)
		}
		for _, fact := range result.NewFacts {
			tx.Assert(fact)
		}
		return tx.Commit()
	}
	if err := kernel.RetractExactFactsBatch(result.RetractFacts); err != nil {
		return err
	}
	return kernel.LoadFacts(result.NewFacts)
}

// recoverDeepRetractions expands the retraction set after corrupt prior rows
// could not identify their exact live atoms. Surviving cache rows corroborate
// existing Cartographer facts only, and are never loaded by this repair.
func recoverDeepRetractions(kernel types.Kernel, db *store.LocalStore, result *DeepResult) error {
	if !result.corruptPrior {
		return nil
	}

	if db == nil {
		return fmt.Errorf("deep scan recovery requires its cache")
	}
	cached, err := db.LoadAllWorldFacts("deep")
	if err != nil {
		return fmt.Errorf("deep scan recovery cannot verify remaining cached facts: %w", err)
	}
	supported := factstore.NewSimpleInMemoryStore()
	for _, fact := range cached {
		if !cartographerFact(fact.Predicate) {
			continue
		}
		if atom, err := (types.Fact{Predicate: fact.Predicate, Args: fact.Args}).ToAtom(); err == nil {
			supported.Add(atom)
		}
	}
	for _, fact := range result.NewFacts {
		if !cartographerFact(fact.Predicate) {
			continue
		}
		if atom, err := fact.ToAtom(); err == nil {
			supported.Add(atom)
		}
	}
	live, err := deepRecoveryEDB(kernel)
	if err != nil {
		return err
	}
	for fact := range live.GetFactsSnapshotSeq() {
		if !cartographerFact(fact.Predicate) {
			continue
		}
		atom, err := fact.ToAtom()
		if err != nil || !supported.Contains(atom) {
			result.RetractFacts = append(result.RetractFacts, fact)
		}
	}
	return nil
}

func cartographerFact(predicate string) bool {
	return predicate == "code_defines" || predicate == "code_calls"
}

func deepRecoveryEDB(kernel types.Kernel) (*core.RealKernel, error) {
	switch kernel := kernel.(type) {
	case *core.RealKernel:
		return kernel, nil
	case *core.CortexKernel:
		return kernel.ShadowKernel()
	default:
		return nil, fmt.Errorf("deep scan recovery cannot read exact stored facts from %T", kernel)
	}
}

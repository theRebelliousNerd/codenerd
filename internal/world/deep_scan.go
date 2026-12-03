package world

import (
	"context"
	"errors"
	"fmt"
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
}

// EnsureDeepFactsInRoot ensures deep world facts for paths under root.
// paths may be absolute or already canonical; both produce the same facts and
// the same deep-cache keys.
func EnsureDeepFactsInRoot(ctx context.Context, root string, paths []string, db *store.LocalStore, workers int) (*DeepResult, error) {
	start := time.Now()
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

	for _, p := range paths {
		if !deepMappableExt(filepath.Ext(p)) {
			continue
		}
		canonical := types.CanonicalPath(root, p)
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
			if db != nil {
				oldInputs, oldFp, loadErr := db.LoadWorldFactsForFile(canonical, "deep")
				if errors.Is(loadErr, store.ErrCorruptWorldCache) {
					mu.Lock()
					corruptPrior = true
					mu.Unlock()
				}
				if loadErr == nil && len(oldInputs) > 0 {
					cachedFp = oldFp
					cachedFacts = make([]core.Fact, 0, len(oldInputs))
					for _, in := range oldInputs {
						cachedFacts = append(cachedFacts, core.Fact{Predicate: in.Predicate, Args: in.Args})
					}
					// Always retract existing deep facts for this file to avoid duplicates.
					mu.Lock()
					retractFacts = append(retractFacts, cachedFacts...)
					mu.Unlock()
				}
			}

			compiled := compiledWorldLanguage(canonical)
			projectionStamp := ""
			if compiled {
				projectionStamp = compiledSymbolStamp
			} else if lang := codemodel.LanguageOf(canonical); lang == codemodel.LangTypeScript || lang == codemodel.LangTSX {
				projectionStamp = typeScriptDeepProjectionStamp
			}
			stampText, currentProjection := strings.CutPrefix(cachedFp, projectionStamp)
			if !currentProjection {
				stampText = ""
			}
			stored, _ := parseContentFingerprint(stampText)
			hash, changed, hashErr := resolveContent(fsPath, cur, stored, time.Now().UnixNano())
			if hashErr != nil {
				// Could not read the bytes. Put the previous rows back so the
				// retract above is not a deletion.
				if len(cachedFacts) > 0 {
					mu.Lock()
					loadFacts = append(loadFacts, cachedFacts...)
					mu.Unlock()
				}
				return
			}
			fp := projectionStamp + formatContentFingerprint(cur, hash)
			if len(cachedFacts) > 0 && !changed {
				// Bytes match. A moved mtime still reuses the parse; write the
				// new stamp so the next call can trust it without hashing.
				if db != nil && fp != cachedFp {
					inputs := make([]store.WorldFactInput, 0, len(cachedFacts))
					for _, f := range cachedFacts {
						inputs = append(inputs, store.WorldFactInput{Predicate: f.Predicate, Args: f.Args})
					}
					_ = db.ReplaceWorldFactsForFile(canonical, "deep", fp, inputs)
				}
				mu.Lock()
				loadFacts = append(loadFacts, cachedFacts...)
				mu.Unlock()
				return
			}

			// Parse deep facts. The Cartographer reads fsPath but labels every
			// fact with the canonical identity.
			c := NewCartographer()
			defer c.Close()
			var deepFacts []core.Fact
			var parseErr error
			if compiled {
				var content []byte
				content, parseErr = os.ReadFile(fsPath)
				if parseErr == nil {
					fp = compiledSymbolStamp + formatContentFingerprint(cur, hashObservedBytes(content))
					if strings.EqualFold(filepath.Ext(fsPath), ".rs") {
						deepFacts, parseErr = c.mapNonGoSnapshot(fsPath, canonical, "rust", content)
					} else {
						deepFacts = compiledDeepFacts(canonical, content)
					}
				}
			} else {
				deepFacts, parseErr = c.MapFileAs(fsPath, canonical)
			}
			if parseErr != nil {
				if compiled && len(cachedFacts) > 0 {
					mu.Lock()
					loadFacts = append(loadFacts, cachedFacts...)
					mu.Unlock()
				}
				return
			}
			if !compiled && len(deepFacts) == 0 && (projectionStamp == "" || len(cachedFacts) == 0) {
				return
			}

			mu.Lock()
			parsed++
			mu.Unlock()
			if db != nil {
				inputs := make([]store.WorldFactInput, 0, len(deepFacts))
				for _, f := range deepFacts {
					inputs = append(inputs, store.WorldFactInput{Predicate: f.Predicate, Args: f.Args})
				}
				_ = db.ReplaceWorldFactsForFile(canonical, "deep", fp, inputs)
			}

			mu.Lock()
			loadFacts = append(loadFacts, deepFacts...)
			mu.Unlock()
		})
	}

	wg.Wait()
	logging.WorldDebug("Deep scan complete: parsed=%d facts=%d duration=%v", parsed, len(loadFacts), time.Since(start))

	return &DeepResult{
		NewFacts:     loadFacts,
		RetractFacts: retractFacts,
		FilesParsed:  parsed,
		Duration:     time.Since(start),
		corruptPrior: corruptPrior,
	}, nil
}

// ApplyDeepResult publishes retractions and measurements as one kernel change
// when the kernel supports transactions.
func ApplyDeepResult(kernel types.Kernel, db *store.LocalStore, result *DeepResult) error {
	if err := recoverDeepRetractions(kernel, db, result); err != nil {
		return err
	}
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

	cached, err := db.LoadAllWorldFacts("deep")
	if err != nil {
		logging.WorldWarn("deep scan recovery cannot verify remaining cached facts: %v", err)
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

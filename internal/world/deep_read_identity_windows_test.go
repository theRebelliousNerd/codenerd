package world

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"codenerd/internal/store"
	"codenerd/internal/world/codemodel"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

const (
	windowsDeepOld = "def before(x):\n    return x\n"
	windowsDeepNew = "def after_(x):\n    return x\n"
)

type windowsDeepProbeID struct {
	volume uint64
	file   [16]byte
}

type windowsDeepBasicInfo struct {
	creation, access, write, change windows.Filetime
	attributes                      uint32
	_                               uint32
}

type windowsDeepMetadata struct {
	id    windowsDeepProbeID
	basic windowsDeepBasicInfo
}

func deepProbeMetadata(path string) (windowsDeepMetadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return windowsDeepMetadata{}, err
	}
	defer f.Close()
	handle := windows.Handle(f.Fd())
	var meta windowsDeepMetadata
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&meta.id)), uint32(unsafe.Sizeof(meta.id))); err != nil {
		return meta, err
	}
	err = windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&meta.basic)), uint32(unsafe.Sizeof(meta.basic)))
	return meta, err
}

func deepProbeSetChangeTime(path string, change windows.Filetime) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	// Zero fields leave the other times and attributes unmodified.
	basic := windowsDeepBasicInfo{change: change}
	return windows.SetFileInformationByHandle(h, windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
}

func deepProbeReplace(path string, old windowsDeepMetadata, mtime time.Time) (natural, forced windowsDeepMetadata, err error) {
	tmp := path + ".replacement"
	if err = os.WriteFile(tmp, []byte(windowsDeepNew), 0600); err != nil {
		return
	}
	if err = os.Chtimes(tmp, mtime, mtime); err != nil {
		return
	}
	if err = os.Rename(tmp, path); err != nil {
		return
	}
	if natural, err = deepProbeMetadata(path); err != nil {
		return
	}
	if err = deepProbeSetChangeTime(path, old.basic.change); err != nil {
		return
	}
	forced, err = deepProbeMetadata(path)
	return
}

func deepProbeSource(t *testing.T, path string) windowsDeepMetadata {
	t.Helper()
	mtime := time.Unix(1700000000, 0)
	require.NoError(t, os.WriteFile(path, []byte(windowsDeepOld), 0600))
	require.NoError(t, os.Chtimes(path, mtime, mtime))
	meta, err := deepProbeMetadata(path)
	require.NoError(t, err)
	return meta
}

func logDeepProbeReplacement(t *testing.T, old, natural, forced windowsDeepMetadata) {
	t.Helper()
	t.Logf("old volume=%x ID=%x ChangeTime=%d LastWriteTime=%d; replacement volume=%x ID=%x natural ChangeTime=%d forced ChangeTime=%d LastWriteTime=%d",
		old.id.volume, old.id.file, old.basic.change.Nanoseconds(), old.basic.write.Nanoseconds(),
		forced.id.volume, forced.id.file, natural.basic.change.Nanoseconds(), forced.basic.change.Nanoseconds(), forced.basic.write.Nanoseconds())
	require.NotEqual(t, [16]byte{}, old.id.file)
	require.Equal(t, old.id.volume, forced.id.volume)
	require.NotEqual(t, old.id.file, forced.id.file, "replacement must be a different file on the same volume")
	require.Equal(t, natural.id, forced.id)
	require.Equal(t, old.basic.change, forced.basic.change, "fixture must isolate identity from clock changes")
	require.Equal(t, old.basic.write, forced.basic.write)
}

func TestWindowsDeepReadPinsIdentityWhileReading(t *testing.T) {
	for _, viaDirectory := range []bool{false, true} {
		name := "file_metadata"
		if viaDirectory {
			name = "directory_metadata"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "snap.py")
			old := deepProbeSource(t, path)
			var bulk map[string]fileGen
			if viaDirectory {
				var ok bool
				bulk, ok = dirContentGens(root)
				require.True(t, ok, "runner temp must supply bulk NTFS metadata")
				require.Contains(t, bulk, filepath.Base(path))
			}

			stable, err := os.Stat(path)
			require.NoError(t, err)
			data, observed, err := readDeepSource(path, stable, stampFromInfo(path, stable, bulk))
			require.NoError(t, err)
			require.Equal(t, windowsDeepOld, string(data))
			require.True(t, observed.genOK, "an unchanged open file retains its generation")
			observed.hash = hashObservedBytes(data)
			now := observed.gen + int64(3*symbolStampQuantum)
			require.True(t, observed.trusts(stampFromInfo(path, stable, bulk), now))

			initial, err := os.Stat(path)
			require.NoError(t, err)
			stamp := stampFromInfo(path, initial, bulk)
			natural, forced, err := deepProbeReplace(path, old, initial.ModTime())
			require.NoError(t, err)
			logDeepProbeReplacement(t, old, natural, forced)

			replacement, err := os.Open(path)
			require.NoError(t, err)
			opened, err := replacement.Stat()
			require.NoError(t, err)
			require.NoError(t, replacement.Close())
			require.Equal(t, initial.Size(), opened.Size())
			require.True(t, initial.ModTime().Equal(opened.ModTime()))
			// A stale pathname observation can lazily adopt the replacement ID.
			t.Logf("os.SameFile(stale path info, replacement handle)=%v", os.SameFile(initial, opened))
			data, observed, err = readDeepSource(path, initial, stamp)
			require.NoError(t, err)
			require.Equal(t, windowsDeepNew, string(data))
			require.False(t, observed.genOK, "fresh input must not inherit stale metadata trust")
		})
	}
}

func TestWindowsDeepCacheDoesNotTrustReplacedSource(t *testing.T) {
	root := t.TempDir()
	const filename = "snap.py"
	path := filepath.Join(root, filename)
	old := deepProbeSource(t, path)
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "deep.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	// Replace only after the actual deep scan has captured pre-read metadata.
	var natural, forced windowsDeepMetadata
	var probeErr error
	reader := func(path string, initial os.FileInfo, stamp contentStamp) ([]byte, contentStamp, error) {
		natural, forced, probeErr = deepProbeReplace(path, old, initial.ModTime())
		if probeErr != nil {
			return nil, stamp, fmt.Errorf("prepare replacement: %w", probeErr)
		}
		return readDeepSource(path, initial, stamp)
	}
	result, err := ensureDeepFactsInRoot(t.Context(), root, []string{path}, db, 1, reader)
	require.NoError(t, err)
	require.NoError(t, probeErr)
	logDeepProbeReplacement(t, old, natural, forced)
	require.Equal(t, 1, result.FilesParsed)
	require.True(t, deepFactsContainSymbol(result.NewFacts, "snap.after_"))
	require.False(t, deepFactsContainSymbol(result.NewFacts, "snap.before"))

	_, fingerprint, err := db.LoadWorldFactsForFile(filename, "deep")
	require.NoError(t, err)
	encoded, ok := strings.CutPrefix(fingerprint, deepProjectionStamp(codemodel.LanguageOf(filename)))
	require.True(t, ok)
	published, ok := parseContentFingerprint(encoded)
	require.True(t, ok)
	require.Equal(t, hashObservedBytes([]byte(windowsDeepNew)), published.hash)
	require.False(t, published.genOK, "persisted stamp must require another content read")
	current, err := os.Stat(path)
	require.NoError(t, err)
	require.False(t, published.trusts(stampFromInfo(path, current, nil), published.gen+int64(3*symbolStampQuantum)))
}

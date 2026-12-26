package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	idPrefix             = "sha256:"
	digestHexLength      = sha256.Size * 2
	copyBufferSize       = 64 * 1024
	maxEmptyReads        = 100
	stagingFilePrefix    = "import-"
	stagingReadBatchSize = 128
)

var (
	// ErrInvalidID reports a BlobID that is not in canonical SHA-256 form.
	ErrInvalidID = errors.New("invalid blob ID")
	// ErrInvalidLimit reports a negative import limit.
	ErrInvalidLimit = errors.New("invalid blob size limit")
	// ErrTooLarge reports input that exceeds the caller-supplied byte limit.
	ErrTooLarge = errors.New("blob exceeds size limit")
	// ErrCorrupt reports an object whose bytes do not match its content address.
	ErrCorrupt = errors.New("blob content does not match its ID")
	// ErrPreparedFinalized reports an attempt to publish staging bytes that were
	// already published or aborted. A PreparedImport is a one-shot capability.
	ErrPreparedFinalized = errors.New("prepared blob is already finalized")
)

// BlobID is a canonical, path-independent content address. Its string form is
// "sha256:" followed by exactly 64 lowercase hexadecimal characters.
type BlobID string

// ParseID validates and returns a canonical BlobID. Absolute paths, traversal,
// uppercase digests, and alternative spellings are rejected.
func ParseID(raw string) (BlobID, error) {
	if len(raw) != len(idPrefix)+digestHexLength || !strings.HasPrefix(raw, idPrefix) {
		return "", fmt.Errorf("%w: expected %s followed by %d lowercase hexadecimal characters", ErrInvalidID, idPrefix, digestHexLength)
	}

	digest := raw[len(idPrefix):]
	for _, c := range digest {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("%w: digest must be lowercase hexadecimal", ErrInvalidID)
		}
	}

	return BlobID(raw), nil
}

func (id BlobID) String() string { return string(id) }

// ImportResult describes bytes already published in the store. Created is true
// only when this Store instance published the destination during this call.
// False also covers a fully verified post-rename recovery whose creating actor
// cannot be proven. Callers must not use Created as a cross-process uniqueness
// decision.
type ImportResult struct {
	ID      BlobID
	Size    int64
	Created bool
}

// PublicationOutcomeUncertainError reports that a content-addressed
// destination was observed or a no-replace rename succeeded before a later
// durability, verification, close, staging-cleanup, or cancellation failure.
// ID and Size bind the exact attempted object. Renamed is true only when this
// Store's rename operation returned success; false includes existing-object
// dedupe and a rename that returned an error before the destination was
// recovered.
//
// Callers must use their owning recovery protocol before retrying. Unwrap
// preserves the original cancellation, corruption, or filesystem cause.
type PublicationOutcomeUncertainError struct {
	ID      BlobID
	Size    int64
	Renamed bool
	Cause   error
}

func (err *PublicationOutcomeUncertainError) Error() string {
	return "blob publication outcome uncertain"
}

func (err *PublicationOutcomeUncertainError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Cause
}

// Store is safe for concurrent use within a process.
type Store struct {
	objectsDir string
	stagingDir string
	// These remain the direct os.File methods in production. Package tests use
	// the narrow callbacks to qualify staging failures without replacing the
	// real file handle or weakening identity checks.
	writeStaging func(*os.File, []byte) (int, error)
	syncStaging  func(*os.File) error
	syncDir      func(string) error
	rename       func(string, string) error
	runtime      *storeRuntime
}

// storeRuntime is shared by every Store opened on the same physical root in
// this process. Store permits multiple handles for dedupe tests and helpers, so
// publication/cleanup/deletion coordination cannot live on one pointer.
type storeRuntime struct {
	maintenance objectBarrier
	objectLocks [256]sync.Mutex
	activeMu    sync.RWMutex
	active      map[string]struct{}
}

var runtimeRegistry struct {
	sync.Mutex
	entries []runtimeEntry
}

type runtimeEntry struct {
	canonical string
	rootInfo  os.FileInfo
	runtime   *storeRuntime
}

// OpenStore opens or creates the blob directories rooted at root. The root must
// be an explicit non-empty path. If root does not exist, its immediate parent
// must already exist as a real directory. Internal directories must be real
// directories, not symbolic links.
func OpenStore(root string) (*Store, error) {
	return openStore(root, syncDirectory, renamePublished)
}

func openStore(root string, syncDir func(string) error, rename func(string, string) error) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("blob store root must not be empty")
	}
	if syncDir == nil || rename == nil {
		return nil, errors.New("blob store filesystem operations must not be nil")
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve blob store root: %w", err)
	}
	absRoot = filepath.Clean(absRoot)

	if err := ensureRootDirectory(absRoot, syncDir); err != nil {
		return nil, err
	}

	objectsDir := filepath.Join(absRoot, "objects")
	algorithmDir := filepath.Join(objectsDir, "sha256")
	stagingDir := filepath.Join(absRoot, "staging")
	for _, item := range []struct {
		path   string
		parent string
	}{
		{objectsDir, absRoot},
		{algorithmDir, objectsDir},
		{stagingDir, absRoot},
	} {
		if err := ensureDirectory(item.path, item.parent, syncDir); err != nil {
			return nil, err
		}
	}
	shared, err := runtimeForRoot(absRoot)
	if err != nil {
		return nil, err
	}

	return &Store{
		objectsDir:   algorithmDir,
		stagingDir:   stagingDir,
		writeStaging: writeStagingFile,
		syncStaging:  syncStagingFile,
		syncDir:      syncDir,
		rename:       rename,
		runtime:      shared,
	}, nil
}

func runtimeForRoot(root string) (*storeRuntime, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("inspect blob store identity: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("blob store identity is not a directory")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve blob store identity: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute blob store identity: %w", err)
	}
	canonical = filepath.Clean(canonical)
	runtimeRegistry.Lock()
	defer runtimeRegistry.Unlock()
	for index := 0; index < len(runtimeRegistry.entries); {
		entry := runtimeRegistry.entries[index]
		// Compare physical identities only while the entry's original name still
		// resolves to that identity. This supports aliases, case-sensitive Windows
		// directories, and safe eviction after remove/recreate without relying on
		// lower-cased path strings.
		current, statErr := os.Stat(entry.canonical)
		if statErr != nil || !os.SameFile(current, entry.rootInfo) {
			runtimeRegistry.entries = append(runtimeRegistry.entries[:index], runtimeRegistry.entries[index+1:]...)
			continue
		}
		if os.SameFile(info, current) {
			return entry.runtime, nil
		}
		index++
	}
	shared := &storeRuntime{maintenance: newObjectBarrier(), active: make(map[string]struct{})}
	runtimeRegistry.entries = append(runtimeRegistry.entries, runtimeEntry{canonical: canonical, rootInfo: info, runtime: shared})
	return shared, nil
}

// Import prepares and immediately publishes a blob through the same one-shot
// implementation used by transactional callers. An exact maxBytes payload is
// accepted, including an empty payload when maxBytes is zero. An error returned
// with a non-zero result can leave an object at that exact address. Callers must
// resolve PublicationOutcomeUncertainError through their own recovery protocol.
func (s *Store) Import(ctx context.Context, src io.Reader, maxBytes int64) (ImportResult, error) {
	prepared, err := s.Prepare(ctx, src, maxBytes)
	if err != nil {
		return ImportResult{}, err
	}
	result, err := prepared.Publish(ctx)
	if err != nil {
		return result, errors.Join(err, prepared.Abort())
	}
	return result, nil
}

// Open opens an immutable object for reading. The caller must close the file.
// Open validates the address and file type but does not re-hash the complete file;
// callers that need an integrity audit should re-import or hash the returned data.
func (s *Store) Open(id BlobID) (*os.File, error) {
	if s == nil {
		return nil, errors.New("nil blob store")
	}
	path, _, err := s.objectPath(id)
	if err != nil {
		return nil, err
	}

	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect blob object: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("open blob object: %w: object is not a regular file", ErrCorrupt)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open blob object: %w", err)
	}
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect opened blob object: %w", err)
	}
	if !openedInfo.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("open blob object: %w: object changed type", ErrCorrupt)
	}
	return file, nil
}

// CleanupStaging removes regular staging files created by this package whose
// modification time is at or before cutoff. Active imports in this Store instance
// are skipped. CleanupStaging must run while the caller holds the Vault's exclusive
// process lock, normally during startup before imports are accepted. The directory
// is read in bounded batches; entries belonging to other producers are untouched.
func (s *Store) CleanupStaging(ctx context.Context, cutoff time.Time) (int, error) {
	if s == nil {
		return 0, errors.New("nil blob store")
	}
	if ctx == nil {
		return 0, errors.New("nil context")
	}
	directory, err := os.Open(s.stagingDir)
	if err != nil {
		return 0, fmt.Errorf("open blob staging directory: %w", err)
	}

	removed := 0
	finish := func(cause error) (int, error) {
		closeErr := directory.Close()
		if closeErr != nil {
			closeErr = fmt.Errorf("close blob staging directory: %w", closeErr)
		}
		return removed, syncAfterCleanup(s.stagingDir, removed, errors.Join(cause, closeErr), s.syncDir)
	}

	for {
		if err := ctx.Err(); err != nil {
			return finish(err)
		}
		entries, readErr := directory.ReadDir(stagingReadBatchSize)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return finish(err)
			}
			name := entry.Name()
			if !strings.HasPrefix(name, stagingFilePrefix) || s.isActive(name) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return finish(fmt.Errorf("inspect blob staging entry: %w", err))
			}
			if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
				continue
			}
			if err := os.Remove(filepath.Join(s.stagingDir, name)); err != nil {
				return finish(fmt.Errorf("remove stale blob staging file: %w", err))
			}
			removed++
		}
		if errors.Is(readErr, io.EOF) {
			return finish(nil)
		}
		if readErr != nil {
			return finish(fmt.Errorf("read blob staging directory: %w", readErr))
		}
	}
}

func (s *Store) objectPath(id BlobID) (path string, digest string, err error) {
	valid, err := ParseID(id.String())
	if err != nil {
		return "", "", err
	}
	digest = valid.String()[len(idPrefix):]
	return filepath.Join(s.objectsDir, digest[:2], digest[2:]), digest, nil
}

func (s *Store) lockForDigest(digest string) *sync.Mutex {
	first, _ := hex.DecodeString(digest[:2])
	return &s.runtime.objectLocks[int(first[0])]
}

func (s *Store) markActive(name string) {
	s.runtime.activeMu.Lock()
	s.runtime.active[name] = struct{}{}
	s.runtime.activeMu.Unlock()
}

func (s *Store) unmarkActive(name string) {
	s.runtime.activeMu.Lock()
	delete(s.runtime.active, name)
	s.runtime.activeMu.Unlock()
}

func (s *Store) isActive(name string) bool {
	s.runtime.activeMu.RLock()
	_, ok := s.runtime.active[name]
	s.runtime.activeMu.RUnlock()
	return ok
}

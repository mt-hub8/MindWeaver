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
	"sync"
)

type preparedState uint8

const (
	preparedOpen preparedState = iota
	preparedPublished
	preparedAborted
)

// PreparedImport owns one bounded, synced staging file. Its bytes are not
// visible through Open until Publish succeeds. Callers must either Publish or
// Abort it. The unexported implementation prevents copying or rebinding the
// capability; its state transition is concurrency-safe and deliberately
// one-shot.
type PreparedImport interface {
	ID() BlobID
	Size() int64
	Publish(context.Context) (ImportResult, error)
	Abort() error
}

type preparedImport struct {
	mu          sync.Mutex
	store       *Store
	file        *os.File
	original    os.FileInfo
	stagingPath string
	stagingName string
	digest      string
	id          BlobID
	size        int64
	state       preparedState
	active      bool
	sourceMoved bool
}

// ID returns the immutable content address computed by Prepare.
func (prepared *preparedImport) ID() BlobID {
	if prepared == nil {
		return ""
	}
	return prepared.id
}

// Size returns the exact number of bytes durably written by Prepare.
func (prepared *preparedImport) Size() int64 {
	if prepared == nil {
		return 0
	}
	return prepared.size
}

// Prepare copies at most maxBytes into a private staging file. The hash is
// computed while streaming; input is never buffered in full. The file and its
// directory entry are synced before this method returns, but the content address
// is not yet visible through Open.
//
// Cancellation is checked before and after every source read, but it cannot
// interrupt a source whose Read method itself blocks forever. Every failure is
// followed by a best-effort Abort and reports any cleanup failure as well.
func (s *Store) Prepare(ctx context.Context, src io.Reader, maxBytes int64) (PreparedImport, error) {
	if s == nil {
		return nil, errors.New("nil blob store")
	}
	if ctx == nil {
		return nil, errors.New("nil context")
	}
	if src == nil {
		return nil, errors.New("nil blob source")
	}
	if maxBytes < 0 {
		return nil, ErrInvalidLimit
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	temp, err := createPreparedTemp(s.stagingDir, stagingFilePrefix)
	if err != nil {
		return nil, fmt.Errorf("create blob staging file: %w", err)
	}
	prepared := &preparedImport{
		store:       s,
		file:        temp,
		stagingPath: temp.Name(),
		stagingName: filepath.Base(temp.Name()),
		state:       preparedOpen,
	}
	initial, err := temp.Stat()
	if err != nil {
		cleanupErr := s.discardUninspectedPrepared(temp)
		return nil, errors.Join(fmt.Errorf("inspect new blob staging identity: %w", err), cleanupErr)
	}
	prepared.original = initial
	s.markActive(prepared.stagingName)
	prepared.active = true
	abort := func(cause error) (PreparedImport, error) {
		return nil, errors.Join(cause, prepared.Abort())
	}
	if !initial.Mode().IsRegular() {
		return abort(fmt.Errorf("%w: new blob staging file is not regular", ErrCorrupt))
	}
	if err := verifyFilePlatformInvariant(temp); err != nil {
		return abort(fmt.Errorf("inspect new blob staging invariant: %w", err))
	}

	hasher := sha256.New()
	size, err := copyBounded(ctx, temp, hasher, src, maxBytes, s.writeStaging)
	if err != nil {
		return abort(err)
	}
	if err := ctx.Err(); err != nil {
		return abort(err)
	}
	if err := s.syncStaging(temp); err != nil {
		return abort(fmt.Errorf("sync blob staging file: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return abort(err)
	}
	original, err := temp.Stat()
	if err != nil {
		return abort(fmt.Errorf("inspect prepared blob identity: %w", err))
	}
	if !original.Mode().IsRegular() || original.Size() != size {
		return abort(fmt.Errorf("%w: prepared blob has unexpected type or size", ErrCorrupt))
	}
	if err := verifyFilePlatformInvariant(temp); err != nil {
		return abort(fmt.Errorf("inspect prepared blob invariant: %w", err))
	}
	prepared.original = original
	if err := s.syncDir(s.stagingDir); err != nil {
		return abort(fmt.Errorf("sync blob staging directory: %w", err))
	}

	prepared.digest = hex.EncodeToString(hasher.Sum(nil))
	prepared.id = BlobID(idPrefix + prepared.digest)
	prepared.size = size
	return prepared, nil
}

func (s *Store) discardUninspectedPrepared(file *os.File) error {
	if file == nil {
		return nil
	}
	_, removeErr := removeUninspectedPreparedIdentity(file, file.Name())
	if removeErr != nil {
		removeErr = fmt.Errorf("remove uninspected blob staging identity: %w", removeErr)
	}
	closeErr := file.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close uninspected blob staging identity: %w", closeErr)
	}
	syncErr := s.syncDir(s.stagingDir)
	if syncErr != nil {
		syncErr = fmt.Errorf("sync blob staging directory after failed inspection: %w", syncErr)
	}
	return errors.Join(removeErr, closeErr, syncErr)
}

// Publish makes the prepared bytes visible at their content address using the
// Store's no-replace publication and deduplication path. Exactly one call may
// attempt publication. A PublicationOutcomeUncertainError can follow the
// atomic rename or observation of an existing destination; callers must retain
// an owning recovery record such as an upload GC candidate or restore residue.
func (prepared *preparedImport) Publish(ctx context.Context) (ImportResult, error) {
	if prepared == nil || prepared.store == nil {
		return ImportResult{}, errors.New("nil prepared blob")
	}
	if ctx == nil {
		return ImportResult{}, errors.New("nil context")
	}
	prepared.mu.Lock()
	defer prepared.mu.Unlock()
	if prepared.state != preparedOpen {
		return ImportResult{}, ErrPreparedFinalized
	}
	if err := ctx.Err(); err != nil {
		return ImportResult{}, err
	}

	created, publishErr := prepared.store.publish(ctx, prepared)
	result := ImportResult{ID: prepared.id, Size: prepared.size, Created: created}
	prepared.state = preparedPublished
	cleanupErr := prepared.cleanupStagingLocked()
	prepared.finishActiveLocked()
	resultErr := errors.Join(publishErr, cleanupErr)
	if publishErr == nil && cleanupErr != nil {
		resultErr = publicationOutcomeUncertain(prepared, created, cleanupErr)
	}
	if resultErr != nil {
		var uncertain *PublicationOutcomeUncertainError
		if publishErr == nil || errors.As(publishErr, &uncertain) {
			return result, resultErr
		}
		return ImportResult{}, resultErr
	}
	return result, nil
}

// Abort permanently revokes publication and removes only this capability's
// staging file. It is safe and idempotent, including after Publish; it never
// removes a published content-addressed object.
func (prepared *preparedImport) Abort() error {
	if prepared == nil {
		return nil
	}
	prepared.mu.Lock()
	defer prepared.mu.Unlock()
	if prepared.store == nil {
		return nil
	}
	if prepared.state == preparedOpen {
		prepared.state = preparedAborted
	}
	err := prepared.cleanupStagingLocked()
	prepared.finishActiveLocked()
	return err
}

func (prepared *preparedImport) cleanupStagingLocked() error {
	if prepared.file == nil {
		return nil
	}
	var cleanupErr error
	if !prepared.sourceMoved {
		if _, removeErr := removePreparedIdentity(prepared.file, prepared.stagingPath, prepared.original); removeErr != nil {
			cleanupErr = fmt.Errorf("remove blob staging identity: %w", removeErr)
		}
	}
	cleanupErr = errors.Join(cleanupErr, prepared.file.Close())
	prepared.file = nil
	if syncErr := prepared.store.syncDir(prepared.store.stagingDir); syncErr != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("sync blob staging directory: %w", syncErr))
	}
	prepared.stagingPath = ""
	return cleanupErr
}

func (prepared *preparedImport) finishActiveLocked() {
	if !prepared.active {
		return
	}
	prepared.store.unmarkActive(prepared.stagingName)
	prepared.active = false
}

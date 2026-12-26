package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// Phase is a stable, path-free description of the current backup operation
// stage. Phases are ordered, but callers must not derive a percentage from
// them or from byte counts.
type Phase string

const (
	PhaseManifest              Phase = "manifest"
	PhaseExactTree             Phase = "exact_tree"
	PhaseArtifactHashes        Phase = "artifact_hashes"
	PhaseDatabaseCopy          Phase = "database_copy"
	PhaseDatabaseQualification Phase = "database_qualification"
	PhaseSourceRecheck         Phase = "source_recheck"
	PhaseCleanup               Phase = "cleanup"
	PhaseComplete              Phase = "complete"
)

// FailureClass is the stable external error taxonomy for backup operations.
// It intentionally carries no path, database content, or provider detail.
type FailureClass string

const (
	FailureCanceled             FailureClass = "canceled"
	FailureInvalid              FailureClass = "invalid"
	FailureCorrupt              FailureClass = "corrupt"
	FailureUnsupported          FailureClass = "unsupported"
	FailureCleanupRequired      FailureClass = "cleanup_required"
	FailurePublicationUncertain FailureClass = "publication_uncertain"
	FailureInternal             FailureClass = "internal"
)

// Summary contains only bounded aggregate facts proven by Verify or Restore.
type Summary struct {
	SchemaVersion     int   `json:"schema_version"`
	ArtifactCount     int   `json:"artifact_count"`
	BlobCount         int   `json:"blob_count"`
	VerifiedBytes     int64 `json:"verified_bytes"`
	DatabaseBytes     int64 `json:"database_bytes"`
	ReferencedBlobIDs int   `json:"referenced_blob_ids"`
}

// Progress is a monotonic snapshot. Total counts and bytes are commitments
// from the validated manifest, not a completion percentage.
type Progress struct {
	Phase             Phase `json:"phase"`
	ArtifactCount     int   `json:"artifact_count"`
	ArtifactsVerified int   `json:"artifacts_verified"`
	BlobCount         int   `json:"blob_count"`
	BlobsVerified     int   `json:"blobs_verified"`
	TotalBytes        int64 `json:"total_bytes"`
	VerifiedBytes     int64 `json:"verified_bytes"`
}

// Outcome is always returned, including on failure. Failure is empty only when
// the selected operation and every required cleanup or publication proof
// succeed.
type Outcome struct {
	Succeeded       bool         `json:"succeeded"`
	Failure         FailureClass `json:"failure,omitempty"`
	CleanupRequired bool         `json:"cleanup_required"`
	Summary         Summary      `json:"summary"`
}

// ScratchCleanupSummary reports one bounded pass over crash residues. A true
// Truncated value must be surfaced to the operator and followed by another
// explicit pass; it is never treated as complete cleanup.
type ScratchCleanupSummary struct {
	Examined  int  `json:"examined"`
	Removed   int  `json:"removed"`
	Truncated bool `json:"truncated"`
}

type classifiedFailure struct {
	class FailureClass
	cause error
}

func (failure *classifiedFailure) Error() string {
	if failure == nil {
		return "backup operation failed"
	}
	return "backup operation failed: " + string(failure.class)
}

// Format keeps every common fmt rendering on the same path-free public
// representation. The retained cause remains available only to errors.Is.
func (failure *classifiedFailure) Format(state fmt.State, verb rune) {
	message := failure.Error()
	if verb == 'q' {
		_, _ = fmt.Fprintf(state, "%q", message)
		return
	}
	_, _ = io.WriteString(state, message)
}

// Is preserves cancellation and stable sentinel checks without exposing the
// internal cause (which may contain a local path) through Unwrap or formatting.
func (failure *classifiedFailure) Is(target error) bool {
	return failure != nil && errors.Is(failure.cause, target)
}

// FailureClassOf returns the stable, path-free class carried by a public
// backup error. It returns an empty class for nil.
func FailureClassOf(err error) FailureClass {
	if err == nil {
		return ""
	}
	var classified *classifiedFailure
	if errors.As(err, &classified) {
		return classified.class
	}
	return classifyBackupFailure(err)
}

type operationFailure struct {
	class FailureClass
	err   error
}

func (failure *operationFailure) Error() string { return failure.err.Error() }
func (failure *operationFailure) Unwrap() error { return failure.err }

func failOperation(class FailureClass, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		class = FailureCanceled
	}
	return &operationFailure{class: class, err: err}
}

func failVerify(class FailureClass, err error) error { return failOperation(class, err) }

func outcomeFromResult(summary Summary, err error) (Outcome, error) {
	outcome := Outcome{Summary: summary}
	if err == nil {
		outcome.Succeeded = true
		return outcome, nil
	}
	class := classifyBackupFailure(err)
	outcome.Failure = class
	outcome.CleanupRequired = errors.Is(err, ErrCleanupResidual)
	return outcome, &classifiedFailure{class: class, cause: err}
}

func failedOutcome(class FailureClass, cause error) (Outcome, error) {
	return Outcome{Failure: class}, &classifiedFailure{class: class, cause: cause}
}

func emitVerifyProgress(callback func(Progress), progress Progress) (err error) {
	if callback == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			err = failVerify(FailureInternal, errors.New("backup: progress callback failed"))
		}
	}()
	callback(progress)
	return nil
}

func classifyPrincipalOperationError(err error) error {
	if err == nil {
		return nil
	}
	var explicit *operationFailure
	if errors.As(err, &explicit) || errors.Is(err, ErrCleanupResidual) ||
		errors.Is(err, ErrPublicationUncertain) || errors.Is(err, ErrUnsupportedPlatform) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return failVerify(FailureCanceled, err)
	}
	return failVerify(FailureInternal, err)
}

func classifyBackupFailure(err error) FailureClass {
	if err == nil {
		return ""
	}
	var explicit *operationFailure
	if errors.As(err, &explicit) {
		return explicit.class
	}
	switch {
	case errors.Is(err, ErrPublicationUncertain):
		return FailurePublicationUncertain
	case errors.Is(err, ErrUnsupportedPlatform):
		return FailureUnsupported
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return FailureCanceled
	case errors.Is(err, ErrCleanupResidual):
		return FailureCleanupRequired
	}
	return FailureInternal
}

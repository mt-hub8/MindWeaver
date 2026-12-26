package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/backup"
)

func manifestStatus(manifest backup.Manifest) backupOperationStatus {
	total := manifest.Database.Size
	for _, artifact := range manifest.Blobs {
		total += artifact.Size
	}
	return backupOperationStatus{
		State: backupStateSucceeded, Phase: "complete",
		ArtifactCount: len(manifest.Blobs) + 1, BlobCount: len(manifest.Blobs), TotalBytes: total,
	}
}

func outcomeStatus(outcome backup.Outcome) backupOperationStatus {
	return backupOperationStatus{
		State: backupStateSucceeded, Phase: "complete",
		ArtifactCount: outcome.Summary.ArtifactCount,
		BlobCount:     outcome.Summary.BlobCount,
		TotalBytes:    outcome.Summary.VerifiedBytes,
	}
}

func verifiedExistingBackupStatus(outcome backup.Outcome) backupOperationStatus {
	status := outcomeStatus(outcome)
	status.State = backupStateNeedsAttention
	status.Phase = "attention"
	status.FailureCode = "BACKUP_EXISTING_VERIFIED"
	return status
}

func backupErrorStatus(err error) backupOperationStatus {
	if errors.Is(err, backup.ErrCleanupResidual) {
		return backupAttentionStatus("BACKUP_CLEANUP_REQUIRED")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return backupCanceledStatus()
	}
	class := backup.FailureClassOf(err)
	switch {
	case isDiskFull(err):
		return backupFailedStatus("BACKUP_DISK_FULL")
	case class == backup.FailureUnsupported:
		return backupFailedStatus("BACKUP_DESTINATION_UNSUPPORTED")
	case class == backup.FailureInvalid:
		return backupFailedStatus("BACKUP_DESTINATION_INVALID")
	case class == backup.FailureCorrupt:
		return backupFailedStatus("BACKUP_CORRUPT")
	case class == backup.FailureCleanupRequired:
		return backupAttentionStatus("BACKUP_CLEANUP_REQUIRED")
	case class == backup.FailurePublicationUncertain:
		return backupAttentionStatus("BACKUP_PUBLICATION_UNCERTAIN")
	default:
		return backupFailedStatus("BACKUP_FAILED")
	}
}

func backupFailedStatus(code string) backupOperationStatus {
	return backupOperationStatus{State: backupStateFailed, Phase: "complete", FailureCode: code}
}

func backupAttentionStatus(code string) backupOperationStatus {
	return backupOperationStatus{State: backupStateNeedsAttention, Phase: "attention", FailureCode: code}
}

func backupCanceledStatus() backupOperationStatus {
	return backupOperationStatus{State: backupStateCanceled, Phase: "complete", FailureCode: "BACKUP_CANCELLED"}
}

func classifyBackupAdmission(err error) error {
	if errors.Is(err, backup.ErrActiveVaultOverlap) || backup.FailureClassOf(err) == backup.FailureInvalid {
		return errBackupDestinationInvalid
	}
	if backup.FailureClassOf(err) == backup.FailureUnsupported {
		return errBackupDestinationInvalid
	}
	return errBackupDestinationInvalid
}

func backupTerminal(state backupOperationState) bool {
	switch state {
	case backupStateSucceeded, backupStateFailed, backupStateCanceled, backupStateNeedsAttention:
		return true
	default:
		return false
	}
}

func backupOperationID(processNonce [sha256.Size]byte, idempotency string, requestHash [sha256.Size]byte) string {
	digest := sha256.New()
	_, _ = digest.Write([]byte("mindweaver:backup-create-operation:v1\x00"))
	_, _ = digest.Write(processNonce[:])
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write([]byte(idempotency))
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write(requestHash[:])
	return hex.EncodeToString(digest.Sum(nil))
}

func validBackupOperationID(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validBackupIdempotency(value string) bool {
	if value == "" || len(value) > maxIdempotencyBytes || !utf8.ValidString(value) {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func validAbsoluteBackupPath(value string) bool {
	if value == "" || len(value) > maxBackupDestinationBytes || !utf8.ValidString(value) ||
		!filepath.IsAbs(value) || filepath.Clean(value) != value {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	leaf := filepath.Base(value)
	return leaf != "." && leaf != string(filepath.Separator) && leaf != ""
}

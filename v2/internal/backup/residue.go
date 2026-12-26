package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	residueReceiptVersion    = 1
	residueBindingVersion    = 2
	maxResidueReceiptBytes   = 4 << 10
	maxResidueBindingBytes   = 4 << 10
	maxResiduePageSize       = 256
	maxResidueScanEntries    = maxExactTreeEntries
	residueReceiptPrefix     = ".mindweaver-residue-"
	residueReceiptSuffix     = ".json"
	residueBindingSuffix     = ".identity.json"
	residueTempPrefix        = ".mindweaver-residue-temp-"
	startupVerifyScratchLeaf = "MindWeaver-Recovery-Verify-v1"
	liveVerifyScratchPrefix  = "MindWeaver-Backup-Live-Verify-v1-"
)

var (
	ErrResidueActive   = errors.New("backup: residue operation is still active")
	ErrResidueConflict = errors.New("backup: residue changed since it was listed")
)

// ResidueState is derived from the immutable receipt and the retained parent
// topology. The receipt itself is never rewritten, avoiding torn state updates.
type ResidueState string

const (
	ResidueStateStaging              ResidueState = "staging"
	ResidueStatePublicationUncertain ResidueState = "publication_uncertain"
	ResidueStatePublicationCleanup   ResidueState = "publication_cleanup_pending"
	ResidueStateReceiptOnly          ResidueState = "receipt_only"
	ResidueStateConflict             ResidueState = "conflict"
)

// Residue is an immutable compare-and-swap token returned by ListResidues.
// Identity and Revision are opaque and both are required by RecoverResidue.
type Residue struct {
	ID              string       `json:"id"`
	Revision        string       `json:"revision"`
	Identity        string       `json:"identity"`
	Kind            string       `json:"kind"`
	State           ResidueState `json:"state"`
	StagingName     string       `json:"staging_name"`
	DestinationName string       `json:"destination_name"`
}

// ResiduePage is bounded by both the requested page size and a fixed maximum
// number of direct parent entries scanned. No prefix-only directory is owned.
type ResiduePage struct {
	Items     []Residue `json:"items"`
	Truncated bool      `json:"truncated"`
}

type residueReceipt struct {
	Version         int    `json:"version"`
	ID              string `json:"id"`
	Revision        string `json:"revision"`
	ParentIdentity  string `json:"parent_identity"`
	Kind            string `json:"kind"`
	StagingName     string `json:"staging_name"`
	DestinationName string `json:"destination_name"`
}

// residueBinding is written only after the staging directory has been opened
// and assigned a persistent filesystem identity. It is immutable, canonical,
// and published atomically. A receipt authorizes discovery; this second record
// is what authorizes deletion of a staging, cleanup, or destination directory.
type residueBinding struct {
	Version         int    `json:"version"`
	ID              string `json:"id"`
	ReceiptRevision string `json:"receipt_revision"`
	ParentIdentity  string `json:"parent_identity"`
	Kind            string `json:"kind"`
	StagingName     string `json:"staging_name"`
	DestinationName string `json:"destination_name"`
	TreeIdentity    string `json:"tree_identity"`
}

type residueObservation struct {
	state           ResidueState
	identity        string
	stagingInfo     os.FileInfo
	destinationInfo os.FileInfo
	bindingInfo     os.FileInfo
}

func residueKindForPrefix(prefix string) (string, error) {
	switch prefix {
	case stagingPrefix:
		return "backup", nil
	case restorePrefix:
		return "restore", nil
	case verifyScratchPrefix:
		return "verify", nil
	default:
		return "", errors.New("backup: unsupported staging prefix")
	}
}

func validResidueLeaf(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name &&
		!strings.ContainsAny(name, `/\\`) && filepath.VolumeName(name) == "" && validPlatformLeaf(name)
}

func validDestinationLeaf(name string) bool {
	if !validResidueLeaf(name) {
		return false
	}
	return !managedDestinationLeaf(name)
}

func managedDestinationLeaf(name string) bool {
	for _, prefix := range []string{
		stagingPrefix,
		restorePrefix,
		verifyScratchPrefix,
		residueReceiptPrefix,
		residueTempPrefix,
		startupVerifyScratchLeaf,
		liveVerifyScratchPrefix,
	} {
		if hasPlatformReservedPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func rejectManagedDestinationAncestor(parent *retainedDirectory) error {
	if parent == nil || parent.root == nil || parent.identity.info == nil {
		return errors.New("backup: destination parent capability is unavailable")
	}
	return visitRetainedAncestorsFromWitness(parent, func(directory *retainedDirectory) error {
		managed, err := retainedManagedDestinationAncestor(directory)
		if err != nil {
			return err
		}
		if managed {
			return errors.New("backup: destination is inside a managed staging namespace")
		}
		return nil
	})
}

func validHexToken(value string, encodedBytes int) bool {
	if len(value) != encodedBytes*2 || strings.ToLower(value) != value {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == encodedBytes
}

func residueReceiptName(id string) string {
	return residueReceiptPrefix + id + residueReceiptSuffix
}

func residueBindingName(id string) string {
	return residueReceiptPrefix + id + residueBindingSuffix
}

func parseResidueReceiptName(name string) (string, bool) {
	if !strings.HasPrefix(name, residueReceiptPrefix) || !strings.HasSuffix(name, residueReceiptSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, residueReceiptPrefix), residueReceiptSuffix)
	return id, validHexToken(id, 16)
}

func parseResidueBindingName(name string) (string, bool) {
	if !strings.HasPrefix(name, residueReceiptPrefix) || !strings.HasSuffix(name, residueBindingSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, residueReceiptPrefix), residueBindingSuffix)
	return id, validHexToken(id, 16)
}

func receiptForStaging(staging *stagingDirectory) residueReceipt {
	return residueReceipt{
		Version:         residueReceiptVersion,
		ID:              staging.operationID,
		Revision:        staging.revision,
		ParentIdentity:  staging.parentIdentity,
		Kind:            staging.kind,
		StagingName:     staging.name,
		DestinationName: staging.destinationName,
	}
}

func residueReceiptRevision(receipt residueReceipt) (string, error) {
	receipt.Revision = ""
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func validateResidueReceipt(receipt residueReceipt) error {
	if receipt.Version != residueReceiptVersion || !validHexToken(receipt.ID, 16) ||
		!validHexToken(receipt.Revision, sha256.Size) ||
		(receipt.Kind != "backup" && receipt.Kind != "restore" && receipt.Kind != "verify") ||
		!validResidueLeaf(receipt.StagingName) || !validDestinationLeaf(receipt.DestinationName) ||
		len(receipt.ParentIdentity) == 0 || len(receipt.ParentIdentity) > 160 {
		return errors.New("backup: invalid residue receipt")
	}
	prefix := stagingPrefix
	if receipt.Kind == "restore" {
		prefix = restorePrefix
	} else if receipt.Kind == "verify" {
		prefix = verifyScratchPrefix
	}
	if receipt.StagingName != prefix+receipt.ID {
		return errors.New("backup: residue staging name differs from its operation ID")
	}
	expectedRevision, err := residueReceiptRevision(receipt)
	if err != nil || expectedRevision != receipt.Revision {
		return errors.New("backup: residue receipt revision mismatch")
	}
	return nil
}

// ListResidues performs a bounded direct-child scan of one retained target
// parent. Staging-looking directories without strict receipts are ignored.
func ListResidues(ctx context.Context, parentPath string, limit int) (page ResiduePage, resultErr error) {
	if ctx == nil {
		return ResiduePage{}, errors.New("backup: nil residue listing context")
	}
	if limit < 1 || limit > maxResiduePageSize {
		return ResiduePage{}, fmt.Errorf("backup: residue page size must be between 1 and %d", maxResiduePageSize)
	}
	parent, err := openRetainedDirectory(parentPath)
	if err != nil {
		return ResiduePage{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, parent.Close()) }()
	return listResiduesRoot(ctx, parent, limit)
}

func listResiduesRoot(
	ctx context.Context,
	parent *retainedDirectory,
	limit int,
) (page ResiduePage, resultErr error) {
	if ctx == nil || parent == nil || parent.root == nil {
		return ResiduePage{}, errors.New("backup: invalid retained residue listing")
	}
	if limit < 1 || limit > maxResiduePageSize {
		return ResiduePage{}, fmt.Errorf("backup: residue page size must be between 1 and %d", maxResiduePageSize)
	}
	parentIdentity, err := persistentDirectoryIdentityToken(parent)
	if err != nil {
		return ResiduePage{}, err
	}
	rootInfo, err := parent.root.Stat(".")
	if err != nil {
		return ResiduePage{}, err
	}
	cursor, err := openExactTreeDirectory(parent, rootInfo, ".")
	if err != nil {
		return ResiduePage{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, closeExactTreeDirectory(parent, rootInfo, cursor)) }()
	receiptNames := make(map[string]string, limit)
	bindingNames := make(map[string]string, limit)
	scanned := 0
	finished := false
	for {
		if err := ctx.Err(); err != nil {
			return ResiduePage{}, err
		}
		entries, readErr := cursor.file.ReadDir(directoryReadBatch)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return ResiduePage{}, readErr
		}
		for _, entry := range entries {
			scanned++
			if scanned > maxResidueScanEntries {
				page.Truncated = true
				finished = true
				break
			}
			if id, ok := parseResidueReceiptName(entry.Name()); ok {
				if _, duplicate := receiptNames[id]; duplicate {
					return ResiduePage{}, fmt.Errorf("backup: duplicate residue receipt ID %s", id)
				}
				receiptNames[id] = entry.Name()
				continue
			}
			if id, ok := parseResidueBindingName(entry.Name()); ok {
				if _, duplicate := bindingNames[id]; duplicate {
					return ResiduePage{}, fmt.Errorf("backup: duplicate residue binding ID %s", id)
				}
				bindingNames[id] = entry.Name()
			}
		}
		if finished || errors.Is(readErr, io.EOF) {
			break
		}
		if len(entries) == 0 {
			return ResiduePage{}, errors.New("backup: zero-progress residue directory read")
		}
	}
	ids := make([]string, 0, len(receiptNames)+len(bindingNames))
	seen := make(map[string]struct{}, len(receiptNames)+len(bindingNames))
	for id := range receiptNames {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range bindingNames {
		if _, exists := seen[id]; !exists {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	page.Items = make([]Residue, 0, min(limit, len(ids)))
	for _, id := range ids {
		if len(page.Items) == limit {
			page.Truncated = true
			break
		}
		if name := receiptNames[id]; name != "" {
			receipt, _, err := readResidueReceipt(ctx, parent, name)
			if err != nil {
				return ResiduePage{}, fmt.Errorf("backup: inspect residue receipt %s: %w", name, err)
			}
			if receipt.ParentIdentity != parentIdentity {
				return ResiduePage{}, fmt.Errorf("backup: residue receipt %s belongs to a different parent", name)
			}
			observation, err := classifyResidue(ctx, parent, receipt)
			if err != nil {
				return ResiduePage{}, err
			}
			page.Items = append(page.Items, residueFromReceipt(receipt, observation))
			continue
		}
		binding, receipt, info, err := readStandaloneResidueBinding(ctx, parent, bindingNames[id])
		if err != nil {
			return ResiduePage{}, fmt.Errorf("backup: inspect standalone residue binding %s: %w", bindingNames[id], err)
		}
		if binding.ParentIdentity != parentIdentity {
			return ResiduePage{}, fmt.Errorf("backup: standalone residue binding %s belongs to a different parent", bindingNames[id])
		}
		observation, err := classifyStandaloneResidueBinding(parent, binding, info)
		if err != nil {
			return ResiduePage{}, err
		}
		page.Items = append(page.Items, residueFromReceipt(receipt, observation))
	}
	return page, nil
}

func residueFromReceipt(receipt residueReceipt, observation residueObservation) Residue {
	return Residue{
		ID: receipt.ID, Revision: receipt.Revision, Identity: observation.identity, Kind: receipt.Kind,
		State: observation.state, StagingName: receipt.StagingName, DestinationName: receipt.DestinationName,
	}
}

func classifyResidue(ctx context.Context, parent *retainedDirectory, receipt residueReceipt) (residueObservation, error) {
	binding, bindingInfo, bindingExists, bindingErr := readResidueBinding(ctx, parent, receipt)
	if err := ctx.Err(); err != nil {
		return residueObservation{}, err
	}
	stagingExists, stagingToken, stagingInfo, err := observeResidueDirectory(parent, receipt.StagingName)
	if err != nil {
		return residueObservation{}, err
	}
	destinationExists, destinationToken, destinationInfo, err := observeResidueDirectory(parent, receipt.DestinationName)
	if err != nil {
		return residueObservation{}, err
	}
	observation := residueObservation{
		state: ResidueStateReceiptOnly, identity: "none", stagingInfo: stagingInfo,
		destinationInfo: destinationInfo, bindingInfo: bindingInfo,
	}
	existing := 0
	for _, exists := range []bool{stagingExists, destinationExists} {
		if exists {
			existing++
		}
	}
	if existing == 0 {
		if bindingErr != nil || bindingExists {
			observation.state = ResidueStateConflict
			observation.identity = "conflict"
		}
		return observation, nil
	}
	if bindingErr != nil || !bindingExists || existing > 1 ||
		(stagingExists && stagingToken == "") ||
		(destinationExists && destinationToken == "") {
		observation.state = ResidueStateConflict
		observation.identity = "conflict"
		return observation, nil
	}
	currentToken := destinationToken
	if stagingExists {
		currentToken = stagingToken
	}
	if currentToken != binding.TreeIdentity {
		observation.state = ResidueStateConflict
		observation.identity = "conflict"
		return observation, nil
	}
	switch {
	case stagingExists:
		observation.state = ResidueStateStaging
		observation.identity = stagingToken
	case destinationExists:
		observation.state = ResidueStatePublicationUncertain
		observation.identity = destinationToken
	}
	return observation, nil
}

func classifyStandaloneResidueBinding(
	parent *retainedDirectory,
	binding residueBinding,
	bindingInfo os.FileInfo,
) (residueObservation, error) {
	stagingExists, _, stagingInfo, err := observeResidueDirectory(parent, binding.StagingName)
	if err != nil {
		return residueObservation{}, err
	}
	destinationExists, destinationToken, destinationInfo, err := observeResidueDirectory(parent, binding.DestinationName)
	if err != nil {
		return residueObservation{}, err
	}
	observation := residueObservation{
		state: ResidueStateReceiptOnly, identity: "none", stagingInfo: stagingInfo,
		destinationInfo: destinationInfo, bindingInfo: bindingInfo,
	}
	if stagingExists || (destinationExists && destinationToken == "") ||
		(stagingExists && destinationExists) {
		observation.state = ResidueStateConflict
		observation.identity = "conflict"
		return observation, nil
	}
	if destinationExists {
		if destinationToken != binding.TreeIdentity {
			observation.state = ResidueStateConflict
			observation.identity = "conflict"
			return observation, nil
		}
		observation.state = ResidueStatePublicationCleanup
		observation.identity = destinationToken
	}
	return observation, nil
}

func observeResidueDirectory(
	parent *retainedDirectory,
	name string,
) (exists bool, token string, info os.FileInfo, resultErr error) {
	info, err := parent.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil, nil
	}
	if err != nil {
		return false, "", nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return true, "", info, nil
	}
	directory, err := openExpectedDirectory(parent, name, directoryIdentity{info: info})
	if err != nil {
		return true, "", info, err
	}
	defer func() { resultErr = errors.Join(resultErr, directory.Close()) }()
	token, err = persistentDirectoryIdentityToken(directory)
	if err != nil {
		return true, "", info, err
	}
	return true, token, info, nil
}

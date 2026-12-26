package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

// Artifact describes one exact regular file inside a backup.
type Artifact struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	BlobID string `json:"blob_id,omitempty"`
}

// Manifest is the complete portable backup contract. Blobs are sorted by ID.
type Manifest struct {
	FormatVersion       int        `json:"format_version"`
	SchemaVersion       int        `json:"schema_version"`
	CreatedAtUnixMicros int64      `json:"created_at_unix_micros"`
	Database            Artifact   `json:"database"`
	Blobs               []Artifact `json:"blobs"`
}

func readManifestRoot(ctx context.Context, root *retainedDirectory, relative string) (Manifest, error) {
	manifest, _, err := readManifestWireRoot(ctx, root, relative)
	return manifest, err
}

// readManifestWireRoot returns the exact bounded wire representation together
// with the validated manifest. Verify uses the wire bytes as a source
// commitment so a semantically equivalent rewrite is still detected.
func readManifestWireRoot(
	ctx context.Context,
	root *retainedDirectory,
	relative string,
) (Manifest, []byte, error) {
	if ctx == nil {
		return Manifest{}, nil, errors.New("backup: nil manifest context")
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, nil, err
	}
	file, info, err := openRootRegularFile(root, relative)
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("backup: open manifest: %w", err)
	}
	if info.Size() > maxManifestBytes {
		_ = file.Close()
		return Manifest{}, nil, errors.New("backup: manifest exceeds size limit")
	}
	var encoded bytes.Buffer
	_, readErr := copyContext(ctx, &encoded, io.LimitReader(file, maxManifestBytes+1))
	data := encoded.Bytes()
	stableErr := verifyOpenedRootFile(root, relative, file, info)
	closeErr := file.Close()
	if err := errors.Join(readErr, stableErr, closeErr); err != nil {
		return Manifest{}, nil, fmt.Errorf("backup: read manifest: %w", err)
	}
	if len(data) > maxManifestBytes {
		return Manifest{}, nil, errors.New("backup: manifest exceeds size limit")
	}
	manifest, err := decodeManifest(ctx, data)
	if err != nil {
		return Manifest{}, nil, err
	}
	return manifest, bytes.Clone(data), nil
}

func decodeManifest(ctx context.Context, data []byte) (Manifest, error) {
	if err := rejectDuplicateJSONFields(ctx, data); err != nil {
		return Manifest{}, fmt.Errorf("backup: invalid manifest JSON: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err := validateManifestJSONSchema(ctx, data); err != nil {
		return Manifest{}, fmt.Errorf("backup: invalid manifest schema: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("backup: decode manifest: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("backup: manifest has trailing JSON")
	}
	if err := validateManifest(manifest); err != nil {
		return Manifest{}, fmt.Errorf("backup: invalid manifest: %w", err)
	}
	return manifest, nil
}

func validateManifestJSONSchema(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	manifest, err := exactJSONObject(data, "manifest",
		[]string{"format_version", "schema_version", "created_at_unix_micros", "database", "blobs"}, nil)
	if err != nil {
		return err
	}
	if _, err := exactJSONObject(manifest["database"], "database artifact",
		[]string{"path", "size", "sha256"}, []string{"blob_id"}); err != nil {
		return err
	}

	var blobs []json.RawMessage
	if err := json.Unmarshal(manifest["blobs"], &blobs); err != nil {
		return errors.New("field \"blobs\" must be an array")
	}
	if blobs == nil {
		return errors.New("field \"blobs\" must be a non-null array")
	}
	if len(blobs) > maxBackupArtifacts-1 {
		return fmt.Errorf("backup artifact count exceeds limit %d", maxBackupArtifacts)
	}
	for index, raw := range blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := exactJSONObject(raw, fmt.Sprintf("blob artifact %d", index),
			[]string{"path", "size", "sha256", "blob_id"}, nil); err != nil {
			return err
		}
	}
	return nil
}

func exactJSONObject(raw []byte, label string, required, optional []string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%s must be an object", label)
	}
	allowed := make(map[string]struct{}, len(required)+len(optional))
	for _, field := range required {
		allowed[field] = struct{}{}
	}
	for _, field := range optional {
		allowed[field] = struct{}{}
	}
	for field := range object {
		if _, ok := allowed[field]; !ok {
			return nil, fmt.Errorf("%s contains unknown field %q", label, field)
		}
	}
	for _, field := range required {
		value, ok := object[field]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%s requires non-null field %q", label, field)
		}
	}
	for _, field := range optional {
		if value, ok := object[field]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%s field %q must not be null", label, field)
		}
	}
	return object, nil
}

func writeManifestRoot(root *retainedDirectory, relative string, manifest Manifest) error {
	if !safeRelativePath(relative) {
		return errors.New("backup: unsafe manifest destination path")
	}
	if err := validateManifest(manifest); err != nil {
		return fmt.Errorf("backup: refuse invalid manifest write: %w", err)
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("backup: encode manifest: %w", err)
	}
	if len(encoded) >= maxManifestBytes {
		return errors.New("backup: encoded manifest exceeds size limit")
	}
	encoded = append(encoded, '\n')
	file, err := root.root.OpenFile(filepath.FromSlash(relative), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("backup: create manifest: %w", err)
	}
	_, writeErr := file.Write(encoded)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("backup: persist manifest: %w", err)
	}
	return nil
}

func validateManifest(manifest Manifest) error {
	supported, err := store.SupportedSchemaVersion()
	if err != nil {
		return err
	}
	if manifest.FormatVersion != FormatVersion {
		return fmt.Errorf("unsupported format version %d", manifest.FormatVersion)
	}
	if manifest.SchemaVersion < 1 || manifest.SchemaVersion > supported {
		return fmt.Errorf("unsupported schema version %d (supported through %d)", manifest.SchemaVersion, supported)
	}
	if manifest.CreatedAtUnixMicros <= 0 {
		return errors.New("invalid creation time")
	}
	if manifest.Blobs == nil {
		return errors.New("blob artifacts must be a non-null array")
	}
	if len(manifest.Blobs) > maxBackupArtifacts-1 {
		return fmt.Errorf("backup artifact count exceeds limit %d", maxBackupArtifacts)
	}
	if manifest.Database.BlobID != "" {
		return errors.New("database artifact must not have a blob ID")
	}
	if err := validateArtifact(manifest.Database, databasePath, ""); err != nil {
		return fmt.Errorf("database artifact: %w", err)
	}
	aggregateBytes := manifest.Database.Size
	if aggregateBytes > maxBackupBytes {
		return fmt.Errorf("backup aggregate bytes exceed limit %d", maxBackupBytes)
	}
	previous := ""
	for index, artifact := range manifest.Blobs {
		id, err := blob.ParseID(artifact.BlobID)
		if err != nil {
			return fmt.Errorf("blob %d: %w", index, err)
		}
		if previous != "" && artifact.BlobID <= previous {
			return errors.New("blob artifacts must be strictly sorted and unique")
		}
		previous = artifact.BlobID
		if err := validateArtifact(artifact, blobArtifactPath(id), id.String()[7:]); err != nil {
			return fmt.Errorf("blob %d: %w", index, err)
		}
		if artifact.Size > maxBackupBytes-aggregateBytes {
			return fmt.Errorf("backup aggregate bytes exceed limit %d", maxBackupBytes)
		}
		aggregateBytes += artifact.Size
	}
	return nil
}

func validateArtifact(artifact Artifact, wantPath, wantDigest string) error {
	if artifact.Path != wantPath || !safeRelativePath(artifact.Path) {
		return errors.New("artifact path is not canonical")
	}
	if artifact.Size < 0 || artifact.Size > maxArtifactBytes {
		return errors.New("artifact size is outside the supported bound")
	}
	if !lowerSHA256(artifact.SHA256) {
		return errors.New("artifact digest is not lowercase SHA-256")
	}
	if wantDigest != "" && artifact.SHA256 != wantDigest {
		return errors.New("blob artifact digest differs from its content address")
	}
	return nil
}

func cloneManifest(manifest Manifest) Manifest {
	manifest.Blobs = cloneArtifacts(manifest.Blobs)
	return manifest
}

func cloneArtifacts(artifacts []Artifact) []Artifact {
	cloned := make([]Artifact, len(artifacts))
	copy(cloned, artifacts)
	return cloned
}

func manifestsEqual(left, right Manifest) bool {
	if left.FormatVersion != right.FormatVersion ||
		left.SchemaVersion != right.SchemaVersion ||
		left.CreatedAtUnixMicros != right.CreatedAtUnixMicros ||
		left.Database != right.Database ||
		len(left.Blobs) != len(right.Blobs) {
		return false
	}
	for index := range left.Blobs {
		if left.Blobs[index] != right.Blobs[index] {
			return false
		}
	}
	return true
}

func rejectDuplicateJSONFields(ctx context.Context, data []byte) error {
	return rejectDuplicateJSONFieldsBounded(ctx, data, maxManifestJSONDepth, maxManifestJSONTokens)
}

func rejectDuplicateJSONFieldsBounded(ctx context.Context, data []byte, maxDepth, maxTokens int) error {
	if ctx == nil {
		return errors.New("backup: nil JSON validation context")
	}
	if maxDepth < 1 || maxTokens < 1 {
		return errors.New("backup: invalid JSON validation bounds")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	tokenCount := 0
	nextToken := func() (json.Token, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tokenCount >= maxTokens {
			return nil, fmt.Errorf("backup: manifest JSON token count exceeds limit %d", maxTokens)
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		tokenCount++
		return token, nil
	}
	var walk func(int) error
	walk = func(depth int) error {
		if depth > maxDepth {
			return fmt.Errorf("backup: manifest JSON depth exceeds limit %d", maxDepth)
		}
		token, err := nextToken()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				keyToken, err := nextToken()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok {
					return errors.New("object key is not text")
				}
				if _, duplicate := seen[key]; duplicate {
					return fmt.Errorf("duplicate field %q", key)
				}
				seen[key] = struct{}{}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			closing, err := nextToken()
			if err != nil || closing != json.Delim('}') {
				return errors.New("invalid object ending")
			}
		case '[':
			for decoder.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			closing, err := nextToken()
			if err != nil || closing != json.Delim(']') {
				return errors.New("invalid array ending")
			}
		default:
			return errors.New("unexpected JSON delimiter")
		}
		return nil
	}
	if err := walk(1); err != nil {
		return err
	}
	if _, err := nextToken(); err == nil {
		return errors.New("trailing JSON value")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func safeRelativePath(value string) bool {
	return value != "" && !strings.Contains(value, "\\") && !strings.ContainsRune(value, '\x00') &&
		!filepath.IsAbs(filepath.FromSlash(value)) && filepath.ToSlash(filepath.Clean(filepath.FromSlash(value))) == value &&
		value != "." && value != ".." && !strings.HasPrefix(value, "../")
}

func blobArtifactPath(id blob.BlobID) string {
	digest := id.String()[7:]
	return "blobs/objects/sha256/" + digest[:2] + "/" + digest[2:]
}

func lowerSHA256(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}

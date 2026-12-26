package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

func TestReadManifestRequiresExactCompleteSchema(t *testing.T) {
	schemaVersion, err := store.SupportedSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	id, err := blob.ParseID("sha256:" + digest)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(Manifest{
		FormatVersion:       FormatVersion,
		SchemaVersion:       schemaVersion,
		CreatedAtUnixMicros: 1,
		Database: Artifact{
			Path:   databasePath,
			Size:   1,
			SHA256: strings.Repeat("0", 64),
		},
		Blobs: []Artifact{{
			Path:   blobArtifactPath(id),
			Size:   1,
			SHA256: digest,
			BlobID: id.String(),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeAndRead := func(t *testing.T, data []byte) error {
		t.Helper()
		path := filepath.Join(t.TempDir(), manifestFileName)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readManifest(path)
		return err
	}
	if err := writeAndRead(t, canonical); err != nil {
		t.Fatalf("canonical manifest rejected: %v", err)
	}

	for _, test := range []struct {
		name    string
		wantErr string
		mutate  func(t *testing.T, data []byte) []byte
	}{
		{
			name:    "top-level case alias",
			wantErr: `manifest contains unknown field "FORMAT_VERSION"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					object["FORMAT_VERSION"] = object["format_version"]
					delete(object, "format_version")
				})
			},
		},
		{
			name:    "top-level case alias alongside canonical field",
			wantErr: `manifest contains unknown field "FORMAT_VERSION"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					object["FORMAT_VERSION"] = json.RawMessage("999")
				})
			},
		},
		{
			name:    "missing required top-level field",
			wantErr: `manifest requires non-null field "created_at_unix_micros"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					delete(object, "created_at_unix_micros")
				})
			},
		},
		{
			name:    "zero creation time",
			wantErr: "invalid creation time",
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					object["created_at_unix_micros"] = json.RawMessage("0")
				})
			},
		},
		{
			name:    "missing blobs",
			wantErr: `manifest requires non-null field "blobs"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					delete(object, "blobs")
				})
			},
		},
		{
			name:    "null blobs",
			wantErr: `manifest requires non-null field "blobs"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateJSONObject(t, data, func(object map[string]json.RawMessage) {
					object["blobs"] = json.RawMessage("null")
				})
			},
		},
		{
			name:    "database case alias",
			wantErr: `database artifact contains unknown field "SHA256"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateNestedJSONObject(t, data, "database", func(object map[string]json.RawMessage) {
					object["SHA256"] = object["sha256"]
					delete(object, "sha256")
				})
			},
		},
		{
			name:    "database missing required field",
			wantErr: `database artifact requires non-null field "size"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateNestedJSONObject(t, data, "database", func(object map[string]json.RawMessage) {
					delete(object, "size")
				})
			},
		},
		{
			name:    "database null blob ID",
			wantErr: `database artifact field "blob_id" must not be null`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateNestedJSONObject(t, data, "database", func(object map[string]json.RawMessage) {
					object["blob_id"] = json.RawMessage("null")
				})
			},
		},
		{
			name:    "database non-empty blob ID",
			wantErr: "database artifact must not have a blob ID",
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateNestedJSONObject(t, data, "database", func(object map[string]json.RawMessage) {
					object["blob_id"] = json.RawMessage(`"sha256:` + digest + `"`)
				})
			},
		},
		{
			name:    "blob case alias",
			wantErr: `blob artifact 0 contains unknown field "Blob_ID"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateBlobJSONObject(t, data, 0, func(object map[string]json.RawMessage) {
					object["Blob_ID"] = object["blob_id"]
					delete(object, "blob_id")
				})
			},
		},
		{
			name:    "blob missing required field",
			wantErr: `blob artifact 0 requires non-null field "blob_id"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateBlobJSONObject(t, data, 0, func(object map[string]json.RawMessage) {
					delete(object, "blob_id")
				})
			},
		},
		{
			name:    "blob unknown nested field",
			wantErr: `blob artifact 0 contains unknown field "unexpected"`,
			mutate: func(t *testing.T, data []byte) []byte {
				return mutateBlobJSONObject(t, data, 0, func(object map[string]json.RawMessage) {
					object["unexpected"] = json.RawMessage("true")
				})
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := writeAndRead(t, test.mutate(t, canonical))
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("readManifest error = %v, want containing %q", err, test.wantErr)
			}
		})
	}
}

func TestManifestScannerAndProductBoundsAreEnforced(t *testing.T) {
	t.Run("JSON depth", func(t *testing.T) {
		data := []byte(strings.Repeat("[", 5) + "0" + strings.Repeat("]", 5))
		err := rejectDuplicateJSONFieldsBounded(t.Context(), data, 4, 100)
		if err == nil || !strings.Contains(err.Error(), "depth") {
			t.Fatalf("depth error = %v", err)
		}
	})
	t.Run("JSON tokens", func(t *testing.T) {
		err := rejectDuplicateJSONFieldsBounded(t.Context(), []byte(`[0,0,0,0,0]`), 8, 5)
		if err == nil || !strings.Contains(err.Error(), "token count") {
			t.Fatalf("token error = %v", err)
		}
	})
	t.Run("JSON cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := rejectDuplicateJSONFields(ctx, []byte(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("scanner cancellation error = %v", err)
		}
	})
	t.Run("read manifest cancellation", func(t *testing.T) {
		rootPath := t.TempDir()
		if err := os.WriteFile(filepath.Join(rootPath, manifestFileName), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := openRetainedDirectory(rootPath)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := readManifestRoot(ctx, root, manifestFileName); !errors.Is(err, context.Canceled) {
			t.Fatalf("read manifest cancellation error = %v", err)
		}
	})

	schemaVersion, err := store.SupportedSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	base := Manifest{
		FormatVersion:       FormatVersion,
		SchemaVersion:       schemaVersion,
		CreatedAtUnixMicros: 1,
		Database: Artifact{
			Path: databasePath, Size: 1, SHA256: strings.Repeat("0", 64),
		},
		Blobs: []Artifact{},
	}
	t.Run("artifact count", func(t *testing.T) {
		manifest := base
		manifest.Blobs = make([]Artifact, maxBackupArtifacts)
		err := validateManifest(manifest)
		if err == nil || !strings.Contains(err.Error(), "artifact count") {
			t.Fatalf("artifact-count error = %v", err)
		}
	})
	t.Run("aggregate bytes", func(t *testing.T) {
		manifest := base
		manifest.Database.Size = maxArtifactBytes
		for index := 1; index <= 8; index++ {
			digest := fmt.Sprintf("%064x", index)
			id, err := blob.ParseID("sha256:" + digest)
			if err != nil {
				t.Fatal(err)
			}
			manifest.Blobs = append(manifest.Blobs, Artifact{
				Path: blobArtifactPath(id), Size: maxArtifactBytes, SHA256: digest, BlobID: id.String(),
			})
		}
		err := validateManifest(manifest)
		if err == nil || !strings.Contains(err.Error(), "aggregate bytes") {
			t.Fatalf("aggregate-byte error = %v", err)
		}
	})
}

func TestMaximumLegalManifestFitsAndRoundTrips(t *testing.T) {
	schemaVersion, err := store.SupportedSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	perArtifactSize := maxBackupBytes / int64(maxBackupArtifacts)
	manifest := Manifest{
		FormatVersion:       FormatVersion,
		SchemaVersion:       schemaVersion,
		CreatedAtUnixMicros: int64(1<<63 - 1),
		Database: Artifact{
			Path: databasePath, Size: perArtifactSize, SHA256: strings.Repeat("0", 64),
		},
		Blobs: make([]Artifact, 0, maxBackupArtifacts-1),
	}
	for index := 1; index < maxBackupArtifacts; index++ {
		digest := fmt.Sprintf("%064x", index)
		id, err := blob.ParseID("sha256:" + digest)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Blobs = append(manifest.Blobs, Artifact{
			Path: blobArtifactPath(id), Size: perArtifactSize, SHA256: digest, BlobID: id.String(),
		})
	}
	if err := validateManifest(manifest); err != nil {
		t.Fatalf("maximum legal manifest validation: %v", err)
	}
	root, err := openRetainedDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := writeManifestRoot(root, manifestFileName, manifest); err != nil {
		t.Fatalf("write maximum legal manifest: %v", err)
	}
	info, err := root.root.Stat(manifestFileName)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxManifestBytes {
		t.Fatalf("maximum legal manifest size = %d, limit=%d", info.Size(), maxManifestBytes)
	}
	t.Logf("maximum legal manifest artifacts=%d encoded_bytes=%d limit=%d", maxBackupArtifacts, info.Size(), maxManifestBytes)
	roundTrip, err := readManifestRoot(t.Context(), root, manifestFileName)
	if err != nil {
		t.Fatalf("read maximum legal manifest: %v", err)
	}
	if !manifestsEqual(roundTrip, manifest) {
		t.Fatal("maximum legal manifest changed during round trip")
	}
}

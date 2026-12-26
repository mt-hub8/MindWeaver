package app

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRuntimeBackupAvailabilityIsServerCapability(t *testing.T) {
	root := t.TempDir()
	application := startTestApp(t, Options{ConfigPath: filepath.Join(root, "app.json"), FirstRunVaultRoot: "vault", PDFHelperPath: filepath.Join(root, "missing-helper")})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)
	for _, userAgent := range []string{"Mozilla/5.0 (Windows NT 10.0; Win64; x64)", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"} {
		request := appRequest(t, application, session, http.MethodGet, "/api/v1/runtime", nil)
		request.Header.Set("User-Agent", userAgent)
		response := do(t, client, request)
		var body struct {
			BackupAvailable *bool `json:"backupAvailable"`
		}
		if response.StatusCode != 200 || json.Unmarshal(response.body, &body) != nil || body.BackupAvailable == nil {
			t.Fatalf("runtime lacks explicit capability: %d %s", response.StatusCode, response.body)
		}
		if *body.BackupAvailable != (runtime.GOOS == "windows") {
			t.Fatalf("client UA changed server backup capability: %q -> %v", userAgent, *body.BackupAvailable)
		}
	}
}

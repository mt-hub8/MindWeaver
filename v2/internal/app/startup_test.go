package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
)

// Exercise real resource acquisition. A failure after opening the Vault must
// not retain its lock or require the user to restart the process to try again.
func TestStartupFailureReleasesVaultForImmediateRetry(t *testing.T) {
	for _, stage := range []string{"context store", "route registration", "HTTP timeout"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			options := Options{
				ConfigPath:    filepath.Join(root, "app.json"),
				PDFHelperPath: filepath.Join(root, "missing-helper"),
			}
			bad := options
			var want string
			switch stage {
			case "context store":
				bad.ContextDir = filepath.Join(root, "not-a-directory")
				if err := os.WriteFile(bad.ContextDir, []byte("unrelated file"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = "open project contexts"
			case "route registration":
				bad.ExtraRoutes = []RouteRegistrar{func(*localhttp.Router) error {
					return errors.New("rejected route")
				}}
				want = "rejected route"
			case "HTTP timeout":
				bad.HTTP.WriteTimeout = time.Second
				want = "HTTP write timeout"
			}

			app, err := Start(t.Context(), bad)
			if app != nil {
				shutdownTestApp(t, app)
				t.Fatal("unexpectedly started a listener")
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted %q, got %v", want, err)
			}
			reopened := startTestApp(t, options)
			if reopened.Startup().ConfigCreated {
				t.Fatal("retry should reuse the existing configuration")
			}
			exchangeApp(t, newHTTPClient(t), reopened)
			shutdownTestApp(t, reopened)
		})
	}
}

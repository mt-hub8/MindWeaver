// Package webui embeds the dependency-free browser surface for the local
// workbench. Every public resource is registered as an exact route before the
// loopback router is sealed; there is no filesystem or wildcard asset server.
package webui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"html/template"
	"io/fs"

	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
)

//go:embed static/app.css static/*.js
var assets embed.FS

//go:embed static/index.html
var indexHTML string

var indexTemplate = template.Must(template.New("index").Parse(indexHTML))

// Register installs the three exact unauthenticated UI resources. All data API
// routes remain session protected by localhttp.
func Register(router *localhttp.Router) error {
	if router == nil {
		return fmt.Errorf("webui: nil router")
	}
	css, err := assets.ReadFile("static/app.css")
	if err != nil {
		return fmt.Errorf("webui: read CSS: %w", err)
	}
	js, err := clientScript()
	if err != nil {
		return fmt.Errorf("webui: read JavaScript: %w", err)
	}
	cssPath := hashedPath("css", css)
	jsPath := hashedPath("js", js)

	var index bytes.Buffer
	if err := indexTemplate.Execute(&index, struct{ CSS, JS string }{CSS: cssPath, JS: jsPath}); err != nil {
		return fmt.Errorf("webui: render index: %w", err)
	}
	if err := router.HandlePublicAsset("/", "text/html; charset=utf-8", index.Bytes()); err != nil {
		return fmt.Errorf("webui: register index: %w", err)
	}
	if err := registerAsset(router, cssPath, "text/css; charset=utf-8", css); err != nil {
		return err
	}
	if err := registerAsset(router, jsPath, "text/javascript; charset=utf-8", js); err != nil {
		return err
	}
	return nil
}

// Each file declares a factory. Only start the workbench once all the factories
// are in scope, and keep the bundle private to this page's execution context.
func clientScript() ([]byte, error) {
	names, err := fs.Glob(assets, "static/*.js")
	if err != nil {
		return nil, err
	}
	var script bytes.Buffer
	script.WriteString("\"use strict\";\n(() => {\n")
	for _, name := range names {
		source, err := assets.ReadFile(name)
		if err != nil {
			return nil, err
		}
		script.Write(source)
		script.WriteByte('\n')
	}
	script.WriteString("createWorkbench().start();\n})();\n")
	return script.Bytes(), nil
}

func registerAsset(router *localhttp.Router, routePath, contentType string, body []byte) error {
	if err := router.HandlePublicAsset(routePath, contentType, body); err != nil {
		return fmt.Errorf("webui: register %s: %w", routePath, err)
	}
	return nil
}

func hashedPath(extension string, body []byte) string {
	digest := sha256.Sum256(body)
	return fmt.Sprintf("/assets/app-%x.%s", digest[:12], extension)
}

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/mt-hub8/MindWeaver/v2/internal/app"
	"github.com/mt-hub8/MindWeaver/v2/platform/apperror"
)

func runCodex(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	invalid := apperror.New(apperror.KindInvalid, "cli.codex_flags", "codex requires install, status, uninstall or hook, with absolute -project and -context-dir directories")
	if len(args) == 0 {
		return invalid
	}
	flags := flag.NewFlagSet("codex", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts app.CodexOptions
	flags.StringVar(&opts.Project, "project", "", "absolute Codex project root")
	flags.StringVar(&opts.Directory, "context-dir", "", "absolute local project context directory")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || !filepath.IsAbs(opts.Project) || !filepath.IsAbs(opts.Directory) {
		return invalid
	}
	switch args[0] {
	case "hook":
		return outputError(app.RunCodexHook(ctx, opts, stdin, stdout))
	case "install", "status", "uninstall":
		message, err := app.ConfigureCodex(opts, args[0])
		if err != nil {
			return apperror.Wrap(err, apperror.KindInvalid, "cli.codex_config", "cli.codex", "cannot configure project hooks; check the project, context directory and .codex/hooks.json for links, invalid JSON or conflicting MindWeaver hooks")
		}
		_, err = fmt.Fprintln(stdout, message)
		return outputError(err)
	default:
		return invalid
	}
}

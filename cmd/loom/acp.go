package main

import (
	"context"
	"log/slog"

	"github.com/xzwache/loom/internal/acp"
	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/frontend"
)

// Logs go to stderr: stdout carries the protocol. Each session reads the
// config of its own working directory.
func runACP(ctx context.Context, loadConfig func(string) (config.Config, error), trace bool, log *slog.Logger, e env) {
	dirs := app.UserDirs(e.getenv)
	backend := acp.Backend{
		Open: func(ctx context.Context, request acp.OpenRequest, ui frontend.UI) (*frontend.Session, error) {
			cfg, err := loadConfig(request.Workdir)
			if err != nil {
				return nil, err
			}
			models, err := newModelAccess(cfg, log, e)
			if err != nil {
				return nil, err
			}
			return frontend.Open(ctx, cfg, app.Options{
				Version:   version,
				Workdir:   request.Workdir,
				Dirs:      dirs,
				Catalog:   models.catalog,
				Redact:    models.redact,
				Log:       log,
				Trace:     trace,
				Resume:    request.ResumeSessionID,
				ClientMCP: request.MCPServers,
			}, ui)
		},
		Sessions: func(ctx context.Context, workdir string) ([]app.SessionInfo, error) {
			return app.Sessions(ctx, dirs, workdir)
		},
	}
	log.Info("serving ACP on stdin/stdout", "version", version)
	acp.Serve(ctx, e.stdin, e.stdout, backend, version, log)
	log.Info("ACP connection closed")
}

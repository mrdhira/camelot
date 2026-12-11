package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Wigata-Intech/w-tools/cli"
	"github.com/Wigata-Intech/w-tools/httpx"
	"github.com/axadrn/shadcn-templ/v2/utils"

	"github.com/mrdhira/camelot/services/camelot/config"
	"github.com/mrdhira/camelot/services/camelot/internal/cockpithandler"
	"github.com/mrdhira/camelot/services/camelot/internal/jobshandler"
	"github.com/mrdhira/camelot/services/camelot/internal/searchservice"
	"github.com/mrdhira/camelot/services/camelot/internal/webhookhandler"
	"github.com/mrdhira/camelot/services/camelot/src/app"
)

// serveCommand builds "serve": the web UI on the loopback listener until ctx ends.
func serveCommand(load func() (*config.Config, error), logOut io.Writer) *cli.Command {
	return &cli.Command{
		Name:  "serve",
		Short: "serve the cockpit web UI (loopback only), and with --homelab-enabled the homelab webhook receiver",
		Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
			appZone(a.config.Zone)
			if a.config.BehindProxy {
				release, err := claimOwner(a.config.DB)
				if err != nil {
					return err
				}
				defer release()
			}
			// utils.CN initializes tailwind-merge-go unsynchronized on first use.
			utils.CN("")
			srv := cockpithandler.NewServer(a.config.Listen, a.config.Hosts, a.logger)
			cockpithandler.New(cockpithandler.Config{DocRoots: a.config.DocRoots}, a.logger, a.tasks, a.docs, a.insights, a.feed, searchservice.New(a.tasks, a.docs), a.comments, a.alerts).Routes(srv)
			jobshandler.New(a.logger, a.alerts).Routes(srv)
			var hooks *httpx.Server
			if a.config.Homelab.Enabled {
				routes, err := webhookRoutes(a.config.Homelab.Routes)
				if err != nil {
					return err
				}
				receiver, err := webhookhandler.New(routes, a.logger, a.alerts)
				if err != nil {
					return err
				}
				hooks = webhookhandler.NewServer(a.config.Homelab.Listen, a.logger)
				receiver.Routes(hooks)
			}
			go syncDocs(ctx, a)
			a.logger.InfoContext(ctx, "camelot serving", "url", "http://"+a.config.Listen, "vault", a.config.Vault)
			if hooks == nil {
				return srv.Run(ctx)
			}
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			hooksDone := make(chan error, 1)
			go func() {
				err := hooks.Run(ctx)
				if err != nil {
					cancel(fmt.Errorf("webhook receiver: %w", err))
				}
				hooksDone <- err
			}()
			a.logger.InfoContext(ctx, "homelab webhooks receiving", "url", "http://"+a.config.Homelab.Listen+"/webhooks/{route}", "routes", len(a.config.Homelab.Routes))
			err := srv.Run(ctx)
			hooksErr := <-hooksDone
			if hooksErr != nil {
				hooksErr = fmt.Errorf("webhook receiver: %w", hooksErr)
			}
			return errors.Join(err, hooksErr)
		}),
	}
}

// webhookRoutes reads each route's secret from the environment variable it
// names; a route whose variable is unset or empty refuses the start.
func webhookRoutes(routes []config.Route) ([]webhookhandler.Route, error) {
	out := make([]webhookhandler.Route, 0, len(routes))
	for _, r := range routes {
		secret := os.Getenv(r.SecretEnv)
		if secret == "" {
			return nil, fmt.Errorf("homelab route %q: the environment variable %s holding its secret is unset or empty", r.Path, r.SecretEnv)
		}
		out = append(out, webhookhandler.Route{Name: r.Path, Secret: []byte(secret), Header: r.Header})
	}
	return out, nil
}

// appZone sets the zone the pages show times in.
func appZone(loc *time.Location) {
	app.Zone = loc
}

// docSyncEvery is how often serve compares the document files with their snapshots.
const docSyncEvery = 30 * time.Second

// syncDocs records document changes every docSyncEvery until ctx ends, so an
// edit is recorded near the time it was made even with no page open.
func syncDocs(ctx context.Context, a *deps) {
	t := time.NewTicker(docSyncEvery)
	defer t.Stop()
	for {
		if err := a.docs.Sync(ctx); err != nil && ctx.Err() == nil {
			a.logger.WarnContext(ctx, "document sync failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

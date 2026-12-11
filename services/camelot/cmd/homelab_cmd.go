package cmd

import (
	"context"
	"errors"
	"io"

	"github.com/Wigata-Intech/w-tools/cli"

	"github.com/mrdhira/camelot/services/camelot/config"
	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository"
)

// homelabCommand builds "homelab" and its subcommands.
func homelabCommand(load func() (*config.Config, error), out, logOut io.Writer) *cli.Command {
	var status, source, dedupeKey, ditaDB string
	var limit, days int
	var id int64
	return &cli.Command{
		Name:  "homelab",
		Short: "the homelab alert ledger: alerts, updates, resolve, age-out, import (JSON output)",
		Commands: []*cli.Command{
			{
				Name:  "alerts",
				Short: "alerts, newest last seen first",
				Flags: func(fs *cli.FlagSet) {
					fs.StringVar(&status, "status", "", "open, acked, resolved or aged_out; empty for every status")
					fs.StringVar(&source, "source", "", "only this source (uptime-kuma, beszel…)")
					fs.IntVar(&limit, "limit", alertmodel.DefaultListLimit, "at most this many (1 to 1000)")
				},
				Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
					resp, err := a.alerts.List(ctx, &alertmodel.ListRequest{Status: status, Source: source, Limit: limit})
					if err != nil {
						return err
					}
					return writeJSON(out, resp)
				}),
			},
			{
				Name:  "updates",
				Short: "the container updates",
				Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
					updates, err := a.alerts.Updates(ctx)
					if err != nil {
						return err
					}
					return writeJSON(out, map[string]any{"updates": updates})
				}),
			},
			{
				Name:  "resolve",
				Short: "close an open or acked alert, by --dedupe-key or --id",
				Flags: func(fs *cli.FlagSet) {
					fs.StringVar(&dedupeKey, "dedupe-key", "", "the alert's dedupe key")
					fs.Int64Var(&id, "id", 0, "the alert's id")
				},
				Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
					resp, err := a.alerts.Resolve(ctx, &alertmodel.ResolveRequest{DedupeKey: dedupeKey, ID: id, Actor: a.config.Actor})
					if err != nil {
						return err
					}
					return writeJSON(out, resp)
				}),
			},
			{
				Name:  "age-out",
				Short: "close, as aged_out, the active alerts not seen for --days days",
				Flags: func(fs *cli.FlagSet) {
					fs.IntVar(&days, "days", 0, "days without a repeat")
					fs.Required("days")
				},
				Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
					resp, err := a.alerts.AgeOut(ctx, &alertmodel.AgeOutRequest{OlderThanDays: days, Actor: a.config.Actor})
					if err != nil {
						return err
					}
					return writeJSON(out, resp)
				}),
			},
			{
				Name:  "import",
				Short: "copy dita.db's alerts, container updates and services into the ledger; read-only on dita.db, idempotent",
				Flags: func(fs *cli.FlagSet) {
					fs.StringVar(&ditaDB, "dita-db", "", "the Python pipeline's dita.db; default --homelab-db")
				},
				Run: runWith(load, logOut, func(ctx context.Context, a *deps) error {
					path := ditaDB
					if path == "" {
						path = a.config.Homelab.DB
					}
					if path == "" {
						return errors.New("homelab import: give --dita-db (or --homelab-db, env CAMELOT_HOMELAB_DB)")
					}
					src, err := alertrepository.OpenDitaDB(path, a.config.DB)
					if err != nil {
						return err
					}
					defer func() { _ = src.Close() }()
					resp, err := a.alerts.Import(ctx, src)
					if err != nil {
						return err
					}
					return writeJSON(out, resp)
				}),
			},
		},
	}
}

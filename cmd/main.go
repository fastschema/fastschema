package main

import (
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/google/uuid"
	"github.com/urfave/cli/v2"
)

func main() {
	app := &cli.App{
		Name:  "fastschema",
		Usage: "BaaS",
		Commands: []*cli.Command{
			schemaCommand(),
			backupCommand(),
			contentCommand(),
			{
				Name:  "setup",
				Usage: "Setup the fastschema application",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "username",
						Aliases:  []string{"u"},
						Usage:    "Admin username",
						Required: true,
					},
					&cli.StringFlag{
						Name:     "email",
						Aliases:  []string{"e"},
						Usage:    "Admin email",
						Required: false,
					},
					&cli.StringFlag{
						Name:     "password",
						Aliases:  []string{"p"},
						Usage:    "Admin password",
						Required: true,
					},
					&cli.BoolFlag{
						Name:  "force",
						Usage: "Set up the app even if its server is running. Restart the server afterwards",
					},
				},
				Action: func(c *cli.Context) (err error) {
					if !c.Bool("force") {
						if url := runningServer(c.Args().Get(0)); url != "" {
							return fmt.Errorf("a FastSchema server is running at %s. It would not know the new roles and "+
								"reject the admin until it is restarted. Stop it first, open the setup URL that it printed, "+
								"or use --force if it is another app", url)
						}
					}

					app, err := newApp(c)
					if err != nil {
						return err
					}
					defer closeApp(app, &err)

					if err := toolservice.Setup(
						c.Context,
						app.DB(),
						app.Logger(),
						c.String("username"), c.String("email"), c.String("password"),
					); err != nil {
						return err
					}

					fmt.Println(`Run "fastschema start" to start the server. Restart servers that already use this database.`)
					return nil
				},
			},
			{
				Name:  "start",
				Usage: "Start the fastschema application",
				Action: func(c *cli.Context) (err error) {
					app, err := newApp(c)
					if err != nil {
						return err
					}

					return app.Start()
				},
			},
			{
				Name:  "reset-admin-password",
				Usage: "Reset the admin password",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "password",
						Aliases:  []string{"p"},
						Usage:    "Admin new password",
						Required: true,
					},
					&cli.StringFlag{
						Name:    "id",
						Aliases: []string{"i"},
						Usage:   "Admin user id (UUID)",
					},
					&cli.StringFlag{
						Name:    "username",
						Aliases: []string{"u"},
						Usage:   "Admin username (optional if there is only one admin)",
					},
				},
				Action: func(c *cli.Context) (err error) {
					app, err := newApp(c)
					if err != nil {
						return err
					}
					defer closeApp(app, &err)

					var id uuid.UUID
					if value := c.String("id"); value != "" {
						if id, err = uuid.Parse(value); err != nil {
							return fmt.Errorf("invalid admin user id: %w", err)
						}
					} else if id, err = toolservice.FindAdminID(c.Context, app.DB(), c.String("username")); err != nil {
						return err
					}

					return toolservice.ResetAdminPassword(
						c.Context,
						app.DB(),
						c.String("password"),
						id,
					)
				},
			},
			{
				Name:  "migration",
				Usage: "Manage database migrations",
				Subcommands: []*cli.Command{
					{
						Name:  "create",
						Usage: "Create empty migration files for custom SQL",
						Flags: []cli.Flag{
							&cli.StringFlag{
								Name:     "name",
								Aliases:  []string{"n"},
								Usage:    "Migration name",
								Required: true,
							},
						},
						Action: func(c *cli.Context) (err error) {
							app, err := newApp(c)
							if err != nil {
								return err
							}
							defer closeApp(app, &err)

							_, err = toolservice.MigrationNew(
								c.Context,
								app.DB(),
								c.String("name"),
							)
							return err
						},
					},
					{
						Name:  "generate",
						Usage: "Generate migration from schema diff",
						Flags: []cli.Flag{
							&cli.StringFlag{
								Name:     "name",
								Aliases:  []string{"n"},
								Usage:    "Migration name",
								Required: true,
							},
						},
						Action: func(c *cli.Context) (err error) {
							app, err := newApp(c)
							if err != nil {
								return err
							}
							defer closeApp(app, &err)

							return toolservice.MigrationGenerate(
								c.Context,
								app.DB(),
								c.String("name"),
							)
						},
					},
					{
						Name:  "up",
						Usage: "Apply pending migrations",
						Flags: []cli.Flag{
							&cli.IntFlag{
								Name:    "count",
								Aliases: []string{"c"},
								Usage:   "Number of migrations to apply (0 = all)",
								Value:   0,
							},
							&cli.BoolFlag{
								Name:  "fake",
								Usage: "Only record the migrations as applied, for a database that already has their changes",
							},
						},
						Action: func(c *cli.Context) (err error) {
							app, err := newApp(c)
							if err != nil {
								return err
							}
							defer closeApp(app, &err)

							_, err = toolservice.MigrationUp(
								c.Context,
								app.DB(),
								c.Int("count"),
								c.Bool("fake"),
							)
							return err
						},
					},
					{
						Name:  "down",
						Usage: "Roll back migrations",
						Flags: []cli.Flag{
							&cli.IntFlag{
								Name:    "count",
								Aliases: []string{"c"},
								Usage:   "Number of migrations to roll back",
								Value:   1,
							},
						},
						Action: func(c *cli.Context) (err error) {
							app, err := newApp(c)
							if err != nil {
								return err
							}
							defer closeApp(app, &err)

							_, err = toolservice.MigrationDown(
								c.Context,
								app.DB(),
								c.Int("count"),
							)
							return err
						},
					},
					{
						Name:  "status",
						Usage: "Show migration status",
						Action: func(c *cli.Context) (err error) {
							app, err := newApp(c)
							if err != nil {
								return err
							}
							defer closeApp(app, &err)

							_, _, err = toolservice.MigrationStatus(
								c.Context,
								app.DB(),
							)
							return err
						},
					},
				},
			},
		},
	}

	sort.Sort(cli.FlagsByName(app.Flags))
	sort.Sort(cli.CommandsByName(app.Commands))

	if err := app.Run(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func newApp(c *cli.Context) (*fastschema.App, error) {
	return fastschema.New(&fs.Config{Dir: c.Args().Get(0)})
}

// closeApp closes the database after a command that does not start the server.
func closeApp(app *fastschema.App, err *error) {
	*err = errors.Join(*err, app.Shutdown())
}

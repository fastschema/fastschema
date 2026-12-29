package main

import (
	"errors"
	"fmt"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/urfave/cli/v2"
)

func contentCommand() *cli.Command {
	return &cli.Command{
		Name:  "content",
		Usage: "Manage the content",
		Subcommands: []*cli.Command{{
			Name:  "versions",
			Usage: "Manage the versions of records",
			Subcommands: []*cli.Command{
				{
					Name:      "redact",
					Usage:     "Remove a field from all versions of a schema",
					ArgsUsage: "<schema> <field> [app directory]",
					Action:    redactVersions,
				},
				{
					Name:      "purge",
					Usage:     "Delete all versions of a schema. For a schema that does not exist anymore, use the name of its table",
					ArgsUsage: "<schema> [app directory]",
					Action:    purgeVersions,
				},
			},
		}},
	}
}

// openWithNames opens the app for a command with some names before the app directory.
func openWithNames(c *cli.Context, usage string, names int) (*fastschema.App, error) {
	if count := c.Args().Len(); count < names || count > names+1 {
		return nil, errors.New("usage: fastschema content versions " + usage)
	}

	return fastschema.New(&fs.Config{Dir: c.Args().Get(names)})
}

func redactVersions(c *cli.Context) (err error) {
	app, err := openWithNames(c, "redact <schema> <field> [app directory]", 2)
	if err != nil {
		return err
	}
	defer closeApp(app, &err)

	schemaName, field := c.Args().Get(0), c.Args().Get(1)
	changed, stored, err := app.Services().Version().Redact(c.Context, schemaName, field)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("The field %s was removed from %d versions of %s", field, changed, schemaName)
	if stored {
		text += "\nThe next versions have it again. Add it to versions.exclude of the schema first, and repeat this command"
	}
	_, err = fmt.Fprintln(c.App.Writer, text)

	return err
}

func purgeVersions(c *cli.Context) (err error) {
	app, err := openWithNames(c, "purge <schema> [app directory]", 1)
	if err != nil {
		return err
	}
	defer closeApp(app, &err)

	count, err := app.Services().Version().Purge(c.Context, c.Args().Get(0))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.App.Writer, "%d versions of %s were deleted\n", count, c.Args().Get(0))

	return err
}

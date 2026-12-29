package main

import (
	"errors"
	"fmt"
	"strings"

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
					Usage:     "Remove a field from all versions of a schema. The command fails if no version has it",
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
	result, err := app.Services().Version().Redact(c.Context, schemaName, field)
	if err != nil {
		return err
	}
	former := ""
	if len(result.Unknown) > 0 {
		former = fmt.Sprintf(
			"\nThe versions also have fields that the schema does not have now, by the names that they had at first: %s. "+
				"Repeat the command with such a name, together with \"key:\", to remove one", strings.Join(result.Unknown, ", "),
		)
	}
	if result.Changed == 0 {
		return fmt.Errorf("nothing was removed: no version of %s has the field %s%s", schemaName, field, former)
	}
	text := fmt.Sprintf("The field %s was removed from %s of %s", field, countOf(result.Changed), schemaName)
	if result.Stored {
		text += "\nThe next versions have it again. Add it to versions.exclude of the schema first, and repeat this command"
	}
	_, err = fmt.Fprintln(c.App.Writer, text+former)

	return err
}

func countOf(versions int) string {
	if versions == 1 {
		return "1 version"
	}

	return fmt.Sprintf("%d versions", versions)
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
	_, err = fmt.Fprintf(c.App.Writer, "%s of %s deleted\n", countOf(count), c.Args().Get(0))

	return err
}

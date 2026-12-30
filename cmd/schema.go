package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/urfave/cli/v2"
)

// exitDifferent is the exit code of "schema status" if there is something to do. Errors
// have the code 1.
const exitDifferent = 2

func schemaCommand() *cli.Command {
	return &cli.Command{
		Name:  "schema",
		Usage: "Compare and move schemas between the files and the database",
		Subcommands: []*cli.Command{
			{
				Name:      "status",
				Usage:     "Compare the schemas in the database with the files. The exit code is 0 if they are equal, 2 if not and 1 for an error",
				ArgsUsage: "[app directory]",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "Print JSON"}},
				Action:    schemaStatus,
			},
			{
				Name:      "export",
				Usage:     "Write the schemas of the database to files",
				ArgsUsage: "[app directory]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "dir", Aliases: []string{"d"}, Usage: "Directory for the files (default: data/schemas of the app)"},
					&cli.Int64Flag{Name: "version", Usage: "Version to write (0 = the current one)"},
					&cli.BoolFlag{Name: "force", Usage: "Replace other schema files in the directory and keep a copy of them"},
				},
				Action: schemaExport,
			},
			{
				Name:      "import",
				Usage:     "Make files the current schemas of the database and migrate it. It needs SCHEMA_STORE=database",
				ArgsUsage: "[app directory]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "dir", Aliases: []string{"d"}, Usage: "Directory with all schema files (default: data/schemas of the app)"},
					&cli.BoolFlag{Name: "remove-missing", Usage: "Remove schemas that have no file. Their tables stay"},
					&cli.BoolFlag{Name: "force", Usage: "Import even if the server of the app is running. Restart it afterwards"},
				},
				Action: schemaImport,
			},
		},
	}
}

// appConfig returns the configuration for the directory after the options. Options after it
// would be ignored.
func appConfig(c *cli.Context) (*fs.Config, error) {
	if c.Args().Len() > 1 {
		return nil, fmt.Errorf("too many arguments: %s. All options must be before the app directory",
			strings.Join(c.Args().Tail(), " "))
	}

	return &fs.Config{Dir: c.Args().First()}, nil
}

func schemaStatus(c *cli.Context) error {
	config, err := appConfig(c)
	if err != nil {
		return err
	}
	status, err := fastschema.ReadSchemaStatus(c.Context, config)
	if err != nil {
		return err
	}

	if c.Bool("json") {
		encoder := json.NewEncoder(c.App.Writer)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(status)
	} else {
		err = printSchemaStatus(c.App.Writer, status)
	}
	if err != nil {
		return err
	}
	if !status.IsOK() {
		return cli.Exit("", exitDifferent)
	}

	return nil
}

func printSchemaStatus(w io.Writer, status *schemastore.Status) error {
	lines := []string{
		"Store:    " + status.Store,
		fmt.Sprintf("Files:    %d in %s", status.Files, status.Dir),
	}
	if current := status.Current; current == nil {
		lines = append(lines, "Database: no schemas")
	} else {
		lines = append(lines, fmt.Sprintf("Database: %d, version %d (%s) of %s",
			current.Schemas, current.Version, current.Source, formatTime(current.CreatedAt)))
	}
	if status.Problem != "" {
		lines = append(lines, "Problem:  "+status.Problem)
	}
	if last := status.Last; last != nil && last.State == schemastore.StatePending {
		lines = append(lines, fmt.Sprintf("Version %d of %s is not finished. If no server is changing it now, the next start completes it",
			last.Version, formatTime(last.CreatedAt)))
	} else if last != nil {
		lines = append(lines, fmt.Sprintf("Version %d of %s has failed: %s", last.Version, formatTime(last.CreatedAt), last.Error))
	}

	switch difference := status.Difference; {
	case status.Problem != "":
	case status.Current == nil && status.Files == 0:
		lines = append(lines, "There are neither schema files nor schemas in the database")
	case difference.IsEmpty():
		lines = append(lines, "The files and the database have the same schemas")
	default:
		lines = append(lines, "The files differ from the database:")
		for _, part := range []struct {
			title string
			names []string
		}{{"only in the files", difference.Added}, {"different", difference.Changed}, {"only in the database", difference.Removed}} {
			if len(part.names) > 0 {
				lines = append(lines, "  "+part.title+": "+strings.Join(part.names, ", "))
			}
		}
	}

	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

func formatTime(milliseconds int64) string {
	return time.UnixMilli(milliseconds).UTC().Format("2006-01-02 15:04:05 UTC")
}

func schemaExport(c *cli.Context) error {
	config, err := appConfig(c)
	if err != nil {
		return err
	}
	result, err := fastschema.ExportSchemas(c.Context, config, c.String("dir"), c.Int64("version"), c.Bool("force"))
	if err != nil {
		return err
	}

	text := fmt.Sprintf("Version %d with %d schemas is in %s", result.Version, result.Schemas, result.Dir)
	if result.Backup != "" {
		text += "\nThe files that were replaced are in " + result.Backup
	}
	_, err = fmt.Fprintln(c.App.Writer, text)

	return err
}

func schemaImport(c *cli.Context) error {
	config, err := appConfig(c)
	if err != nil {
		return err
	}
	if !c.Bool("force") {
		if url := runningServer(config.Dir); url != "" {
			return fmt.Errorf("a FastSchema server is running at %s. It would not know the new schemas. "+
				"Stop it first, or use --force if it is another app", url)
		}
	}

	result, err := fastschema.ImportSchemas(config, c.String("dir"), c.Bool("remove-missing"))
	if err != nil {
		return err
	}

	text := fmt.Sprintf("Version %d is the current one", result.Version)
	if result.Difference.IsEmpty() {
		text += ". The schemas are the same as before"
	} else {
		text += ". " + result.Difference.String()
	}
	if removed := result.Difference.Removed; len(removed) > 0 {
		text += fmt.Sprintf("\nThe content of %s is not available anymore. It stays in the tables", strings.Join(removed, ", "))
	}
	_, err = fmt.Fprintln(c.App.Writer, text)

	return err
}

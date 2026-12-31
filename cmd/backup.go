package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/urfave/cli/v2"
	"golang.org/x/term"

	backupservice "github.com/fastschema/fastschema/services/backup"
)

const filesNotIncluded = "The content of uploaded files is NOT in the backup, only their records. Copy the files separately, after the backup"

func backupCommand() *cli.Command {
	passphrase := &cli.StringFlag{
		Name:  "passphrase-file",
		Usage: "File with the passphrase. Without it, the passphrase is read from BACKUP_PASSPHRASE or typed",
	}

	return &cli.Command{
		Name:  "backup",
		Usage: "Make, check and restore encrypted copies of the database",
		Subcommands: []*cli.Command{
			{
				Name:      "create",
				Usage:     "Write a backup of the database to a file. Uploaded files are not included",
				ArgsUsage: "[app directory]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "file", Aliases: []string{"f"}, Usage: "New file for the backup (default: a name with the time in the current directory)"},
					passphrase,
				},
				Action: withPrintableError(createBackup),
			},
			{
				Name:      "verify",
				Usage:     "Check that a backup is complete, unchanged and readable. It needs no database",
				ArgsUsage: "<file>",
				Flags:     []cli.Flag{passphrase},
				Action:    withPrintableError(verifyBackup),
			},
			{
				Name: "restore",
				Usage: "Write a backup into the empty database of an app, which can be of another kind. " +
					"Rules, setters and getters in a backup are code: only restore one that you trust",
				ArgsUsage: "<file> [app directory]",
				Flags: []cli.Flag{
					passphrase,
					&cli.BoolFlag{Name: "force", Usage: "Restore even if a server is running at the address of the app"},
				},
				Action: withPrintableError(restoreBackup),
			},
		},
	}
}

// readPassphrase never takes it from the arguments, which other users of a system can see.
func readPassphrase(c *cli.Context, repeat bool) (string, error) {
	if file := c.String("passphrase-file"); file != "" {
		content, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(content), "\r\n"), nil
	}
	if value := utils.Env("BACKUP_PASSPHRASE"); value != "" {
		return value, nil
	}

	in := int(os.Stdin.Fd())
	if !term.IsTerminal(in) {
		return "", errors.New("the passphrase is missing. Use --passphrase-file or the environment variable BACKUP_PASSPHRASE")
	}
	ask := func(question string) (string, error) {
		fmt.Fprint(os.Stderr, question)
		value, err := term.ReadPassword(in)
		fmt.Fprintln(os.Stderr)
		return string(value), err
	}
	value, err := ask("Passphrase: ")
	if err != nil || !repeat {
		return value, err
	}
	if err := backup.CheckPassphrase(value); err != nil {
		return "", err
	}
	again, err := ask("Passphrase again: ")
	if err == nil && again != value {
		err = errors.New("the passphrases are not the same")
	}

	return value, err
}

func createBackup(c *cli.Context) error {
	config, err := appConfig(c)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(c.App.Writer, filesNotIncluded); err != nil {
		return err
	}
	passphrase, err := readPassphrase(c, true)
	if err != nil {
		return err
	}

	file := c.String("file")
	if file == "" {
		file = backupservice.NewFileName(uuid.New())
	}
	summary, err := fastschema.CreateBackup(c.Context, config, file, passphrase)
	if err != nil {
		return err
	}

	lines := append([]string{fmt.Sprintf("%s has %s in %s", file, contentOf(summary), sizeOf(summary.Size))}, notices(summary)...)
	lines = append(lines, "Nobody can read the backup without the passphrase, and it cannot be found out again")

	return printLines(c.App.Writer, lines)
}

// printable replaces the characters of a backup that could control a terminal or look like
// another line. The names in it can be of anyone.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return ' '
		case unicode.IsPrint(r):
			return r
		}
		return unicode.ReplacementChar
	}, text)
}

func printLines(w io.Writer, lines []string) error {
	_, err := fmt.Fprintln(w, strings.Join(utils.Map(lines, printable), "\n"))

	return err
}

// printableError keeps only the line feeds of a list.
type printableError struct{ error }

func (e printableError) Unwrap() error { return e.error }

func (e printableError) Error() string {
	return strings.Join(utils.Map(strings.Split(e.error.Error(), "\n- "), printable), "\n- ")
}

func withPrintableError(action cli.ActionFunc) cli.ActionFunc {
	return func(c *cli.Context) error {
		if err := action(c); err != nil {
			return printableError{err}
		}
		return nil
	}
}

func contentOf(summary *fastschema.BackupSummary) string {
	return fmt.Sprintf("%d rows of %d tables and %d schemas", summary.Manifest.Rows(), len(summary.Info.Tables), len(summary.Info.Schemas))
}

func sizeOf(size int64) string {
	if size < 1<<20 {
		return fmt.Sprintf("%d KiB", (size+1023)>>10)
	}

	return fmt.Sprintf("%.1f MiB", float64(size)/(1<<20))
}

// notices returns what the user must know about a backup.
func notices(summary *fastschema.BackupSummary) []string {
	info, lines := summary.Info, []string{}
	if len(summary.Manifest.Problems) > 0 {
		lines = append(lines, fmt.Sprintf("WARNING: %s cannot restore some values of this backup. Correct them and make another one:", databaseName(info.Database)))
	}
	for _, problem := range summary.Manifest.Problems {
		lines = append(lines, "- "+problem.String())
	}

	return append(lines, notIncluded(info)...)
}

func notIncluded(info *backup.Info) []string {
	lines := []string{}
	if len(info.NotIncluded.Tables) > 0 {
		lines = append(lines, "Tables that belong to no schema and are not in the backup: "+strings.Join(info.NotIncluded.Tables, ", "))
	}
	if len(info.NotIncluded.Columns) > 0 {
		lines = append(lines, "Columns that belong to no field and are not in the backup: "+strings.Join(info.NotIncluded.Columns, ", "))
	}
	for _, table := range info.NotIncluded.LeftOut {
		lines = append(lines, fmt.Sprintf("The rows of %s are not in the backup: %s", table.Table, table.Reason))
	}

	return lines
}

func verifyBackup(c *cli.Context) error {
	if c.Args().Len() != 1 {
		return errors.New("one file is needed. All options must be before it")
	}
	passphrase, err := readPassphrase(c, false)
	if err != nil {
		return err
	}
	summary, err := fastschema.VerifyBackup(c.Args().First(), passphrase)
	if err != nil {
		return err
	}

	info := summary.Info
	lines := append([]string{
		"The backup is complete and unchanged",
		fmt.Sprintf("It is of %s, from FastSchema %s with %s", info.CreatedAt.UTC().Format(time.DateTime+" UTC"), info.AppVersion, databaseName(info.Database)),
		"It has " + contentOf(summary),
	}, notices(summary)...)

	return printLines(c.App.Writer, append(lines, filesNotIncluded))
}

func databaseName(dialect string) string {
	switch dialect {
	case "sqlite3":
		return "SQLite"
	case "mysql":
		return "MySQL or MariaDB"
	case "postgres":
		return "PostgreSQL"
	}

	return dialect
}

func restoreBackup(c *cli.Context) error {
	if n := c.Args().Len(); n < 1 || n > 2 {
		return errors.New("a file is needed, and the app directory if it is not the current one. All options must be before them")
	}
	config := &fs.Config{Dir: c.Args().Get(1)}
	if !c.Bool("force") {
		if url := runningServer(config.Dir); url != "" {
			return fmt.Errorf("a FastSchema server is running at %s. Stop it first, or use --force if it is another app", url)
		}
	}
	passphrase, err := readPassphrase(c, false)
	if err != nil {
		return err
	}
	result, err := fastschema.RestoreBackup(c.Context, config, c.Args().First(), passphrase)
	if err != nil {
		return err
	}

	return printRestore(c.App.Writer, result)
}

func printRestore(w io.Writer, result *fastschema.BackupRestore) error {
	lines := []string{"Restored " + contentOf(&result.BackupSummary)}
	if result.SchemasDir != "" {
		lines = append(lines, "The schema files are in "+result.SchemasDir)
	}
	lines = append(lines, result.Notes...)
	lines = append(lines, notIncluded(result.Info)...)
	if result.Webhooks > 0 {
		lines = append(lines, fmt.Sprintf("Webhooks that were turned off: %d. Turn them on in the dashboard if this app replaces the old one", result.Webhooks))
	}
	if len(result.Disks) > 0 {
		lines = append(lines, "The content of uploaded files is not in a backup. Copy it now:")
	}
	for _, disk := range result.Disks {
		line := fmt.Sprintf("  disk %s: %d files", disk.Disk, disk.Files)
		if disk.Missing {
			line += ". THIS APP HAS NO DISK WITH THE NAME, add it to STORAGE"
		}
		lines = append(lines, line)
	}
	lines = append(lines, "With another APP_KEY than before, set the secrets of the webhooks again. Everybody has to sign in again")

	return printLines(w, lines)
}

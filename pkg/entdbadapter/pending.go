package entdbadapter

import (
	"context"
	"fmt"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
)

const (
	maxReportedChanges      = 10
	maxReportedChangeLength = 200
)

// warnMissingChanges tells the user of the manual migration mode what the database
// does not have, for example after an update of the app. Queries would fail with
// errors about unknown columns instead.
func (d *Adapter) warnMissingChanges(ctx context.Context) {
	if d.config.Logger == nil {
		return
	}

	formatter := &migrationFormatter{planOnly: true}
	if err := d.diff(ctx, AutoMigrationName, &atlasMigrate.MemDir{}, formatter); err != nil {
		d.config.Logger.Warn(fmt.Sprintf("migration: cannot compare the database with the schemas: %v", err))
		return
	}
	if formatter.planned == nil || len(formatter.planned.Changes) == 0 {
		return
	}

	changes := formatter.planned.Changes
	lines := make([]string, 0, maxReportedChanges+1)
	for _, change := range changes[:min(len(changes), maxReportedChanges)] {
		line := []rune(change.Cmd)
		if len(line) > maxReportedChangeLength {
			line = append(line[:maxReportedChangeLength], '…')
		}
		lines = append(lines, string(line))
	}
	if more := len(changes) - len(lines); more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}

	d.config.Logger.Warn(fmt.Sprintf(
		`migration: the database does not match the schemas. Apply the pending files with "fastschema migration up", `+
			`or create one with "fastschema migration generate" first. Missing changes (%d):`+"\n%s",
		len(changes),
		strings.Join(lines, "\n"),
	))
}

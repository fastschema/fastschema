package entdbadapter

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/require"
)

// histories has the tables whose records have made the versions, by the names in the versions.
type histories map[string]string

var moved = regexp.MustCompile("^UPDATE .* SET .* = '(.*)' WHERE .* = '(.*)'$")
var removed = regexp.MustCompile("^DELETE FROM .* WHERE .* = '(.*)'$")

// exec reports whether the statement is one for the versions.
func (h histories) exec(statement string) (bool, error) {
	if names := removed.FindStringSubmatch(statement); names != nil {
		delete(h, names[1])
		return true, nil
	}
	names := moved.FindStringSubmatch(statement)
	if names == nil {
		return false, nil
	}
	if history, ok := h[names[2]]; ok {
		if h[names[1]] != "" {
			return true, errors.New("two records have the same versions")
		}
		h[names[1]] = history
		delete(h, names[2])
	}
	return true, nil
}

// find answers the queries of versionMoves.
func (r *memoryRows) find(query string, args any, h histories) bool {
	switch {
	case strings.Contains(query, "COUNT(*)"):
		r.left, r.count = 1, 1
	case strings.Contains(query, fs.ContentVersionTable):
		if h[args.([]any)[0].(string)] != "" {
			r.left = 1
		}
	default:
		return false
	}
	return true
}

// checkHistories returns which history is not the one of the table with the content.
func (w *world) checkHistories(c *changeCase, original content) string {
	for table, columns := range original {
		names := []string{}
		for name, history := range w.histories {
			if history == table {
				names = append(names, name)
			}
		}
		if len(names) != 1 {
			return fmt.Sprintf("the history of %s has the names %v", table, names)
		}
		if w.process != "old" && w.process != "new" {
			continue
		}
		for _, value := range columns {
			if value == "" {
				continue
			}
			name := names[0]
			messages := strings.Join(w.log, "\n")
			if place, _, _ := strings.Cut(w.place(value), "."); place != name && strings.Contains(messages, "it is not clear") {
				if !w.older || !strings.Contains(messages, "of _content_versions, which has: ") {
					return fmt.Sprintf("nobody says that the history of %s has another name than its content", table)
				}
			} else if place != name {
				return fmt.Sprintf("the history of %s is the one of %s, but its content is in %s", table, name, place)
			}
		}
	}
	return ""
}

// The history is always the one of the content, whatever was done of the renames.
func TestVersionsInEveryStateOfARename(t *testing.T) {
	eachFirst(t, func(t *testing.T, c *changeCase, first *world, original content) {
		if len(c.changes.RenameTables) == 0 || strings.Contains(c.name, "links") {
			t.Skip("no table with versions is renamed")
		}
		first.histories = histories{}
		for table := range original {
			first.histories[table] = table
		}
		// It is from a table that was removed.
		if last := c.changes.RenameTables[len(c.changes.RenameTables)-1].To; c.old[last] == nil {
			first.histories[StoredName(first.dialect, last)] = "former"
		}
		states(t, c, first, !testing.Short(), func(before, after *world, err error) {
			if problem := after.checkHistories(c, original); problem != "" {
				require.Fail(t, problem, "%s\nbefore: %s\nafter:  %s\n%v\n%s",
					strings.Join(after.path, "\n"), before.key(), after.key(), err, strings.Join(after.log, "\n"))
			}
		})
		for step := range 40 {
			for kind := range faults {
				after := first.clone(fmt.Sprint(step, kind))
				_, err := after.migrate(c, false, map[int]fault{step: kind})
				after.process = map[bool]string{true: "old", false: "new"}[err != nil]
				if errors.Is(err, errKilled) || kind != refused && kind != contextEnds || c.reuse && !slices.Contains([]string{"postgres"}, first.server) {
					continue
				}
				require.Empty(t, after.checkHistories(c, original), "files, %v %s\n%s", err, after.path, after.key())
			}
		}
	})
}

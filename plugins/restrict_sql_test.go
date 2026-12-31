package plugins_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sqlPlugin = `
const tries = (db, c) => ["ATTACH 'data/other.db' AS other", "VACUUM INTO 'data/other.db'", "VACUUM"].forEach(query => {
	for (const run of [() => db.Exec(c, query), () => db.Query(c, query), () => db.Exec(c, query, [])]) {
		try { run(); $collect('done ' + query); } catch (e) { $collect(String(e).split('\n')[0]); }
	}
});
const Job = c => {
	tries($db(), c);
	for (const object of [$db(), $db().Builder('role'), $db().Exec(c, 'UPDATE roles SET name = name', [])]) {
		for (const name of ['DB', 'Conn', 'Raw', 'Limit', 'Driver', 'Config', 'source', 'limits', 'SQLiteDB', 'Underlying']) {
			// Limit of a builder is the one of its query.
			if (object[name] !== undefined && !(name === 'Limit' && object.Where)) $collect('has ' + name);
		}
	}
};
const Config = config => config.AddJob({ name: 'job', schedule: '@daily', run: Job });
export default { Config, Job };
`

func TestRestrictedPluginSQL(t *testing.T) {
	collected := []string{}
	app, plugin := newObjectsPlugin(t, true, sqlPlugin, func(text string) { collected = append(collected, text) })
	require.NoError(t, plugin.RunJob(t.Context(), "job"))
	assert.Len(t, collected, 9)
	for _, text := range collected {
		assert.Contains(t, text, "ATTACH and VACUUM are not permitted")
	}
	for _, dir := range []string{app.Dir(), "."} {
		_, err := os.Stat(filepath.Join(dir, "data", "other.db"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	}
}

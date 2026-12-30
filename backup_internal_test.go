package fastschema

import (
	"testing"

	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/stretchr/testify/assert"
)

func TestCheckBackupVersion(t *testing.T) {
	defer func(version string) { Version = version }(Version)
	for _, tt := range []struct {
		app, from string
		ok        bool
	}{
		{"0.20.0", "0.20.0", true}, {"v0.20.1", "0.20.0", true}, {"0.20.0", "0.9.9", true}, {"1.0.0", "0.99.0", true},
		{"0.20.0", "0.20.1", false}, {"0.20.0", "v0.21.0-beta", false}, {"0.0.0", "9.0.0", true}, {"0.20.0", "0.0.0", true},
	} {
		Version = tt.app
		err := checkBackupVersion(&backup.Info{AppVersion: tt.from})
		if tt.ok {
			assert.NoError(t, err, "%s %s", tt.app, tt.from)
		} else {
			assert.ErrorContains(t, err, "Use the same or a newer version")
		}
	}
}

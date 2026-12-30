package fs

import "errors"

// DefaultBackupKeep is the number of successful backups that are kept.
const DefaultBackupKeep = 5

// BackupConfig controls the backups that root users can make and download. They are off by
// default.
type BackupConfig struct {
	Enabled bool `json:"enabled"`
	// Dir is the directory of the files, by default data/backups of the app. It must not be
	// a part of a disk for uploaded files. Several instances need the same directory.
	Dir string `json:"dir"`
	// Keep is how many successful backups are kept. After each one, older ones are deleted.
	// The default is 5.
	Keep int `json:"keep"`
}

// IsEnabled returns whether the server makes backups.
func (c *BackupConfig) IsEnabled() bool {
	return c != nil && c.Enabled
}

// Clone returns a copy of the backup config.
func (c *BackupConfig) Clone() *BackupConfig {
	if c == nil {
		return nil
	}

	clone := *c
	return &clone
}

// Validate returns an error if a value cannot be used.
func (c *BackupConfig) Validate() error {
	if c.Keep < 0 {
		return errors.New("backup_config.keep (BACKUP_KEEP) must be at least 1")
	}

	return nil
}

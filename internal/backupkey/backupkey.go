// Package backupkey has the cost of the key for a new backup. It is internal, so that no app
// can make its backups weaker.
package backupkey

// WorkFactor is the logarithm of the cost of scrypt. A key needs 128 MiB for a moment, and
// some seconds with the race detector, so tests with many backups use a lower one.
var WorkFactor = 17

//go:build gzipdash

package fastschema

import (
	"embed"

	"github.com/fastschema/fastschema/pkg/gzipfs"
	"github.com/fastschema/fastschema/pkg/utils"

	"io/fs"
)

// The directory is made by internal/gzipdash.
//
//go:embed all:dash-gzip/dash/*
var embedDash embed.FS

var embedDashStatic = gzipfs.New(utils.Must(fs.Sub(embedDash, "dash-gzip")))

//go:build !gzipdash

package fastschema

import (
	"embed"

	"github.com/fastschema/fastschema/pkg/gzipfs"
)

//go:embed all:dash/*
var embedDash embed.FS

var embedDashStatic = gzipfs.New(embedDash)

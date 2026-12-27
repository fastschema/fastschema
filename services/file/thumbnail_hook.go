package file

import (
	"context"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// CheckCreateHook refuses records that point to a thumbnail. Who deletes such a record
// would delete the thumbnail of another file.
func (m *FileService) CheckCreateHook(_ context.Context, s *schema.Schema, data *entity.Entity) error {
	if s.Name != "file" || data == nil {
		return nil
	}

	paths := []string{data.GetString("path")}
	if block, ok := data.Get("$set").(*entity.Entity); ok {
		paths = append(paths, block.GetString("path"))
	}
	if !slices.ContainsFunc(paths, fs.IsThumbnailPath) {
		return nil
	}

	return schema.NewValidationError([]*schema.InvalidField{{
		Field: "path", Rule: "reserved", Message: "path must not be in the directory " + fs.ThumbnailsDir,
	}})
}

// CheckUpdateHook is CheckCreateHook for updates.
func (m *FileService) CheckUpdateHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	data *entity.Entity,
) error {
	return m.CheckCreateHook(ctx, s, data)
}

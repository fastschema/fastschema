package file

import (
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

// Delete deletes files of the user. Root users can delete the files of everyone.
func (m *FileService) Delete(c fs.Context, fileIDs []uuid.UUID) (any, error) {
	conditions := []*db.Predicate{
		db.In("id", utils.Map(fileIDs, func(id uuid.UUID) any {
			return id
		})),
	}
	files, err := db.Builder[*fs.File](m.DB()).Where(conditions...).Get(c)
	if err != nil {
		return nil, errors.InternalServerError("Failed to get files: %s", err)
	}

	if user := c.User(); !user.IsRoot() {
		for _, file := range files {
			if user == nil || user.ID == uuid.Nil || file.OwnerID != user.ID {
				return nil, errors.Forbidden("Only the owner can delete a file")
			}
		}
	}

	if _, err := db.Delete[*fs.File](c, m.DB(), conditions); err != nil {
		return nil, errors.InternalServerError("Failed to delete files: %s", err)
	}

	err = DeleteContent(c, m.Disk, files)
	// The thumbnails must not stay if the content of a file cannot be deleted.
	if failed := m.DeleteThumbnails(c, files); err == nil {
		err = failed
	}

	return nil, err
}

// DeleteContent deletes the content of files whose records are already deleted, so
// an error with one file must not keep the others.
func DeleteContent(c fs.Context, getDisk func(names ...string) fs.Disk, files []*fs.File) error {
	failed := 0
	for _, file := range files {
		// Records referencing an external URL own no storage object; only the row
		// is removed. Calling disk.Delete here would fail (or panic on a nil disk).
		if IsAbsoluteURL(file.Path) {
			continue
		}

		disk := getDisk(file.Disk)
		if disk == nil {
			continue
		}

		if err := disk.Delete(c, file.Path); err != nil {
			c.Logger().Errorf("Failed to delete file %s of disk %s: %s", file.Path, file.Disk, err)
			failed++
		}
	}

	if failed > 0 {
		return errors.InternalServerError("Failed to delete %d of %d files from the disk", failed, len(files))
	}

	return nil
}

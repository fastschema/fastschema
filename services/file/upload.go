package file

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/google/uuid"
)

func (m *FileService) Upload(c fs.Context, _ any) (_ fs.Map, err error) {
	uploadedFiles := make([]*fs.File, 0)
	errorFiles := make([]*fs.File, 0)

	if m.Disk() == nil {
		return nil, errors.InternalServerError("Disk is not configured")
	}

	files, err := c.Files()
	if err != nil {
		return nil, err
	}

	for _, file := range files {
		if fs.IsPage(file.Name, file.Type) {
			c.Logger().Errorf("Error uploading file: %s files are not allowed", file.Type)
			errorFiles = append(errorFiles, file)
			continue
		}

		if _, err := m.Disk().Put(c, file); err != nil {
			c.Logger().Errorf("Error uploading file: %s", err)
			errorFiles = append(errorFiles, file)
			continue
		}

		savedFile, err := m.saveFile(c, file, c.User().ID)
		if err != nil {
			c.Logger().Errorf("Error saving file: %s", err)
			errorFiles = append(errorFiles, file)
		} else {
			uploadedFiles = append(uploadedFiles, savedFile)
		}
	}

	return fs.Map{
		"success": uploadedFiles,
		"error":   errorFiles,
	}, nil
}

func (m *FileService) saveFile(ctx context.Context, file *fs.File, userID uuid.UUID) (*fs.File, error) {
	return db.Create[*fs.File](ctx, m.DB(), fs.Map{
		"disk":     file.Disk,
		"name":     file.Name,
		"path":     file.Path,
		"type":     file.Type,
		"size":     file.Size,
		"owner_id": userID,
	})
}

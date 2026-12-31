package file

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// UploadResponse describes the response of Upload.
type UploadResponse struct {
	Success []*fs.File `json:"success"`
	Error   []*fs.File `json:"error"` // The reason is in the field "error" of a file.
}

func (m *FileService) Upload(c fs.Context, _ any) (_ fs.Map, err error) {
	uploadedFiles := make([]*fs.File, 0)
	errorFiles := make([]*fs.File, 0)

	if m.Disk() == nil {
		return nil, errors.InternalServerError("Disk is not configured")
	}

	// Every file has an owner.
	user := c.User()
	if user == nil {
		return nil, errors.Unauthorized("Only users can upload files")
	}

	ownerID, err := m.ownerOfUploads(c, user)
	if err != nil {
		return nil, err
	}

	disk, err := m.uploadDisk(c)
	if err != nil {
		return nil, err
	}

	files, err := c.Files()
	if err != nil {
		return nil, err
	}

	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()

	fail := func(file *fs.File, reason string) {
		file.Error = reason
		errorFiles = append(errorFiles, file)
	}

	// The errors of the disk and of the database are only for the log.
	for _, file := range files {
		if fs.IsPage(file.Name, file.Type) {
			c.Logger().Errorf("Error uploading file: %s files are not allowed", file.Type)
			fail(file, "Files of this type are not allowed")
			continue
		}

		if _, err := disk.Put(c, file); err != nil {
			c.Logger().Errorf("Error uploading file: %s", err)
			fail(file, "The file could not be stored")
			continue
		}

		savedFile, err := m.saveFile(c, file, ownerID)
		if err != nil {
			c.Logger().Errorf("Error saving file: %s", err)
			if invalid := schema.AsValidationError(err); invalid != nil {
				fail(file, invalid.Message)
			} else {
				fail(file, "The file could not be saved")
			}

			// Nothing refers to the stored file.
			if err := disk.Delete(c, file.Path); err != nil {
				c.Logger().Errorf("Error deleting file that is not saved: %s", err)
			}
			continue
		}

		if fs.IsPrivateDisk(disk) {
			// The file is stored, so an error only means that the answer has no link.
			if savedFile.URL, err = m.URL(savedFile, false); err != nil {
				c.Logger().Errorf("Error creating the link to a file: %s", err)
			}
		}
		if err := m.addThumbnails(savedFile); err != nil {
			c.Logger().Errorf("Error creating the links to thumbnails: %s", err)
		}
		uploadedFiles = append(uploadedFiles, savedFile)
	}

	return fs.Map{
		"success": uploadedFiles,
		"error":   errorFiles,
	}, nil
}

// ownerOfUploads returns the user who owns the files of a request. The files of an API
// key belong to its creator, because the owner must be an account.
func (m *FileService) ownerOfUploads(ctx context.Context, user *fs.User) (uuid.UUID, error) {
	if !user.IsAPIKey() {
		return user.ID, nil
	}

	creatorID := user.APIKeyCreatorID()
	creators, err := db.Builder[*fs.User](m.DB()).Where(db.EQ("id", creatorID)).Count(ctx)
	if err != nil {
		return uuid.Nil, errors.InternalServerError().Wrap(err)
	}
	if creators == 0 {
		return uuid.Nil, errors.UnprocessableEntity(
			"This API key cannot upload files: the user who created it, and who would own the files, does not exist anymore",
		)
	}

	return creatorID, nil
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

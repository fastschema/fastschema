package file

import (
	"slices"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

// DisksResponse has the disks that an upload can choose.
type DisksResponse struct {
	// Private are the names of the private disks.
	Private []string `json:"private"`
	// DefaultPrivate reports whether files are private without a choice.
	DefaultPrivate bool `json:"default_private"`
}

// Disks returns the names of the private disks to users who may upload files. The route
// has no permission of its own, because existing roles would not have it.
func (m *FileService) Disks(c fs.Context, _ any) (*DisksResponse, error) {
	if c.User() == nil {
		return nil, errors.Unauthorized("Unauthorized")
	}
	if !relationaccess.Can(c, "api.file.upload") {
		return nil, errors.Forbidden("Forbidden")
	}

	return &DisksResponse{Private: m.privateDisks(), DefaultPrivate: fs.IsPrivateDisk(m.Disk())}, nil
}

// uploadDisk returns the disk for the files of a request. The parameter is in the URL, so
// that the rule of a permission can use it.
func (m *FileService) uploadDisk(c fs.Context) (fs.Disk, error) {
	name, chosen := c.Args()["disk"]
	private := m.privateDisks()
	if !chosen {
		// The file would be stored on the default disk, which can be public.
		if len(private) > 0 && c.FormValue("disk") != "" {
			return nil, errors.UnprocessableEntity("The disk must be a parameter of the URL, not a field of the form")
		}
		return m.Disk(), nil
	}

	disk := m.Disk()
	if name != disk.Name() {
		if disk = m.Disk(name); disk == nil || !slices.Contains(private, name) {
			return nil, errors.UnprocessableEntity("Files cannot be uploaded to this disk")
		}
	}

	return disk, nil
}

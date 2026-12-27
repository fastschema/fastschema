package file

import (
	"maps"
	"slices"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

// DisksResponse has the disks that an upload of the user can choose.
type DisksResponse struct {
	// Private are the names of the private disks.
	Private []string `json:"private"`
	// DefaultPrivate reports whether files are private without a choice.
	DefaultPrivate bool `json:"default_private"`
	// DefaultAllowed reports whether the user can upload files without a choice.
	DefaultAllowed bool `json:"default_allowed"`
}

// Disks returns the private disks that the user may upload files to. The route has no
// permission of its own, because existing roles would not have it.
func (m *FileService) Disks(c fs.Context, _ any) (*DisksResponse, error) {
	if c.User() == nil {
		return nil, errors.Unauthorized("Unauthorized")
	}

	defaultDisk := m.allowedDisk(c, "")
	disks := &DisksResponse{
		Private:        []string{},
		DefaultPrivate: fs.IsPrivateDisk(defaultDisk),
		DefaultAllowed: defaultDisk != nil,
	}
	for _, name := range m.privateDisks() {
		// The rule can also select another disk than the one of the request.
		if disk := m.allowedDisk(c, name); disk != nil && disk.Name() == name {
			disks.Private = append(disks.Private, name)
		}
	}

	if !disks.DefaultAllowed && len(disks.Private) == 0 {
		return nil, errors.Forbidden("Forbidden")
	}

	return disks, nil
}

// allowedDisk returns the disk for an upload with this name, or nil if the user may not
// send it. Rules read and change the parameters, so they get those of the upload.
func (m *FileService) allowedDisk(c fs.Context, name string) fs.Disk {
	args := c.Args()
	original := maps.Clone(args)
	defer func() {
		clear(args)
		maps.Copy(args, original)
	}()

	delete(args, "disk")
	if name != "" {
		args["disk"] = name
	}
	if !relationaccess.Can(c, "api.file.upload") {
		return nil
	}

	disk, err := m.selectedDisk(args)
	if err != nil {
		return nil
	}

	return disk
}

// uploadDisk returns the disk for the files of a request. The parameter is in the URL, so
// that the rule of a permission can use it.
func (m *FileService) uploadDisk(c fs.Context) (fs.Disk, error) {
	args := c.Args()
	// The file would be stored on the default disk, which can be public.
	if _, chosen := args["disk"]; !chosen && len(m.privateDisks()) > 0 && c.FormValue("disk") != "" {
		return nil, errors.UnprocessableEntity("The disk must be a parameter of the URL, not a field of the form")
	}

	return m.selectedDisk(args)
}

func (m *FileService) selectedDisk(args map[string]string) (fs.Disk, error) {
	disk := m.Disk()
	name, chosen := args["disk"]
	if !chosen || (disk != nil && name == disk.Name()) {
		return disk, nil
	}

	if disk = m.Disk(name); disk == nil || !slices.Contains(m.privateDisks(), name) {
		return nil, errors.UnprocessableEntity("Files cannot be uploaded to this disk")
	}

	return disk, nil
}

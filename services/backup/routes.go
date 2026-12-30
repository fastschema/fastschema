package backupservice

import (
	stderrors "errors"
	"net/http"
	"strconv"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/missingtable"
	"github.com/google/uuid"
)

const missingTable = `The table of the backups does not exist. Create it with "fastschema migration generate" and ` +

	`"fastschema migration up"`

var conflict = errors.CreateErrorFn(http.StatusConflict)

// CreateResource adds the routes for the backups, if they are on. Every handler checks that a
// root user sends the request, because permissions could be given to other roles.
func (s *BackupService) CreateResource(api *fs.Resource) {
	if !s.IsEnabled() {
		return
	}

	id := fs.Args{"id": fs.CreateArg(fs.TypeUUID, "The ID of the backup")}
	api.Group("backup").
		Add(fs.NewResource("list", s.List, &fs.Meta{Get: "/"})).
		Add(fs.NewResource("create", s.Create, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("detail", s.Detail, &fs.Meta{Get: "/:id", Args: id})).
		Add(fs.NewResource("download", s.Download, &fs.Meta{Get: "/:id/download", Args: id})).
		Add(fs.NewResource("delete", s.Delete, &fs.Meta{Delete: "/:id", Args: id}))
}

func (s *BackupService) checkAccess(c fs.Context) error {
	c.Header("Cache-Control", "no-store")
	user := c.User()
	if user == nil {
		return errors.Unauthorized("Only root users can manage backups")
	}
	if user.IsAPIKey() || !user.IsRoot() {
		return errors.Forbidden("Only root users can manage backups")
	}

	return nil
}

func (s *BackupService) failed(c fs.Context, err error) error {
	return missingtable.Error(c, s.app.DB(), err, missingTable, fs.BackupTable)
}

func (s *BackupService) record(c fs.Context, action string, id uuid.UUID) {
	if s.options.Record != nil {
		s.options.Record(c, action, id.String())
	}
}

func (s *BackupService) List(c fs.Context, _ any) (*BackupList, error) {
	if err := s.checkAccess(c); err != nil {
		return nil, err
	}
	if err := s.sweep(c); err != nil {
		return nil, s.failed(c, err)
	}
	backups, err := s.store().find(c, nil)
	if err != nil {
		return nil, s.failed(c, err)
	}

	list := &BackupList{Keep: s.options.Keep, Items: make([]*BackupInfo, 0, len(backups))}
	for _, b := range backups {
		list.Items = append(list.Items, describe(b))
	}

	return list, nil
}

// Create starts a backup. The passphrase is only in memory, until the key is derived.
func (s *BackupService) Create(c fs.Context, input *CreateInput) (*BackupInfo, error) {
	if err := s.checkAccess(c); err != nil {
		return nil, err
	}
	if input == nil {
		input = &CreateInput{}
	}
	if err := backup.CheckPassphrase(input.Passphrase); err != nil {
		return nil, errors.UnprocessableEntity("The passphrase must have at least " + strconv.Itoa(backup.MinPassphrase) +
			" characters and at most 1024 bytes")
	}
	if err := CheckServer(c, s.app.DB()); err != nil {
		return nil, conflict(err.Error())
	}
	if err := backup.CheckSpace(s.options.Dir); err != nil {
		return nil, conflict(err.Error())
	}

	b, err := s.begin(c, c.User().Username, input.Passphrase)
	var badSchemas *schemasError
	switch {
	case stderrors.As(err, &badSchemas):
		return nil, conflict(badSchemas.Error())
	case stderrors.Is(err, errRunning):
		return nil, conflict("A backup is running already")
	case stderrors.Is(err, errShutdown):
		return nil, errors.ServiceUnavailable("The app is being shut down")
	case err != nil:
		return nil, s.failed(c, err)
	case b == nil:
		return nil, errors.NotFound("The backup was deleted")
	}
	s.record(c, "create", b.ID)

	return describe(b), nil
}

func (s *BackupService) backup(c fs.Context) (*fs.Backup, error) {
	if err := s.checkAccess(c); err != nil {
		return nil, err
	}
	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.NotFound("The backup does not exist")
	}
	b, err := s.store().get(c, id)
	if err != nil {
		return nil, s.failed(c, err)
	}
	if b == nil {
		return nil, errors.NotFound("The backup does not exist")
	}

	return b, nil
}

func (s *BackupService) Detail(c fs.Context, _ any) (*BackupInfo, error) {
	b, err := s.backup(c)
	if err != nil {
		return nil, err
	}

	return describe(b), nil
}

// Delete removes a backup and its file. A download that has begun can go on, or prevents it
// on Windows.
func (s *BackupService) Delete(c fs.Context, _ any) (bool, error) {
	b, err := s.backup(c)
	if err != nil {
		return false, err
	}
	if b.State == fs.BackupRunning {
		if err := s.sweep(c); err != nil {
			return false, s.failed(c, err)
		}
		if b, err = s.backup(c); err != nil {
			return false, err
		}
		if b.State == fs.BackupRunning {
			return false, conflict("The backup is still running")
		}
	}
	if !s.removeFile(b) {
		return false, conflict("The file could not be removed. Try again when nobody downloads it")
	}
	if err := s.store().delete(c, b.ID); err != nil {
		return false, s.failed(c, err)
	}
	s.record(c, "delete", b.ID)

	return true, nil
}

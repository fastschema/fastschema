package backupservice

import (
	"context"
	stderrors "errors"
	"io"
	"net/http"
	"os"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

// Download sends the file. The session of the user is checked again for each request.
func (s *BackupService) Download(c fs.Context, _ any) (*fs.HTTPResponse, error) {
	b, err := s.backup(c)
	if err != nil {
		return nil, err
	}
	if b.State != fs.BackupSuccess {
		return nil, conflict("The backup is not complete")
	}
	path, err := s.path(b)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	stat, err := os.Lstat(path)
	if stderrors.Is(err, os.ErrNotExist) || err == nil && !stat.Mode().IsRegular() {
		return nil, errors.NotFound("The file is not in the directory for backups of this server")
	}
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	s.record(c, "download", b.ID)

	return &fs.HTTPResponse{
		Header: http.Header{
			"Content-Type":           {"application/octet-stream"},
			"Content-Disposition":    {`attachment; filename="` + b.File + `"`},
			"Cache-Control":          {"no-store"},
			"X-Content-Type-Options": {"nosniff"},
		},
		Content: &fs.FileContent{Size: stat.Size(), ModTime: stat.ModTime(), Open: func(_ context.Context, offset, length int64) (io.ReadCloser, error) {
			return openPart(path, offset, length)
		}},
	}, nil
}

type filePart struct {
	io.Reader
	io.Closer
}

func openPart(path string, offset, length int64) (io.ReadCloser, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	return filePart{io.NewSectionReader(file, offset, length), file}, nil
}

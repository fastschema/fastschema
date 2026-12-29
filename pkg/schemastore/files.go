package schemastore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/otiai10/copy"
)

// Files is the store with a JSON file for each schema.
type Files struct {
	dir    string
	copies *copies // nil if there are none

	mu      sync.Mutex
	change  bool             // a draft is committed, but the database is not migrated yet
	planned []*db.RenameItem // by the migration for this change
	undo    []*db.RenameItem // of a change that was rolled back
}

var _ Store = (*Files)(nil)

// NewFiles returns the store for a directory, which must exist.
func NewFiles(dir string) *Files {
	return &Files{dir: dir}
}

func (f *Files) Builder(_ context.Context, systemSchemas ...any) (*schema.Builder, error) {
	return schema.NewBuilderFromDir(f.dir, systemSchemas...)
}

func (f *Files) Has(_ context.Context, name string) (bool, error) {
	return utils.IsFileExists(schemaFile(f.dir, name)), nil
}

func (f *Files) Read(_ context.Context, name string) ([]byte, error) {
	return os.ReadFile(schemaFile(f.dir, name))
}

// NewDraft returns a draft that edits the files in place, or a copy of them if they are
// needed as a backup.
func (f *Files) NewDraft(_ context.Context, options DraftOptions) (Draft, error) {
	if err := f.Unfinished(); err != nil {
		return nil, err
	}
	if options.Backup {
		draft, err := newCopiedFiles(f.dir)
		if err != nil {
			return nil, err
		}
		return &filesDraft{Draft: draft, files: f}, nil
	}

	backup, err := readFiles(f.dir)
	if err != nil {
		return nil, err
	}

	return &filesDraft{Draft: &editedFiles{dir: f.dir, backup: backup}, files: f}, nil
}

func schemaFile(dir, name string) string {
	return filepath.Join(dir, name+".json")
}

// editedFiles is a draft in the directory of the schemas.
type editedFiles struct {
	dir    string
	backup map[string][]byte
}

func (d *editedFiles) Save(s *schema.Schema) error {
	return s.SaveToFile(schemaFile(d.dir, s.Name))
}

func (d *editedFiles) Remove(name string) error {
	return os.Remove(schemaFile(d.dir, name))
}

func (d *editedFiles) Builder(systemSchemas ...any) (*schema.Builder, error) {
	return schema.NewBuilderFromDir(d.dir, systemSchemas...)
}

func (d *editedFiles) Commit(context.Context, *db.Changes) error {
	return nil
}

func (d *editedFiles) Rollback(context.Context, error) error {
	return restoreFiles(d.dir, d.backup)
}

func readFiles(dir string) (map[string][]byte, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	files := make(map[string][]byte, len(names))
	for _, name := range names {
		if files[name], err = os.ReadFile(name); err != nil {
			return nil, err
		}
	}

	return files, nil
}

func restoreFiles(dir string, files map[string][]byte) error {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}

	for _, name := range names {
		if _, ok := files[name]; !ok {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}

	for name, data := range files {
		if err := os.WriteFile(name, data, 0600); err != nil {
			return err
		}
	}

	return nil
}

// copiedFiles is a draft in a new directory. Commit exchanges the two directories, so the
// new one is the backup after that.
type copiedFiles struct {
	current   string
	dir       string
	exchanged bool // the files of the draft are in the current directory
	committed bool
}

func newCopiedFiles(current string) (*copiedFiles, error) {
	d := &copiedFiles{current: current, dir: newBackupDir(current)}
	err := os.MkdirAll(d.dir, 0755)
	if err == nil {
		err = copy.Copy(filepath.Clean(current), d.dir)
	}
	if err != nil {
		_ = os.RemoveAll(d.dir)
		return nil, err
	}

	return d, nil
}

// newBackupDir returns the name of a directory in the directory "backup" next to the one
// of the schemas.
func newBackupDir(schemasDir string) string {
	schemasDir = filepath.Clean(schemasDir)
	name := fmt.Sprintf("%s_%s", filepath.Base(schemasDir), time.Now().Format("2006_01_02_150405_.000000"))

	return filepath.Join(filepath.Dir(schemasDir), "backup", strings.ReplaceAll(name, ".", ""))
}

func (d *copiedFiles) Save(s *schema.Schema) error {
	return s.SaveToFile(schemaFile(d.dir, s.Name))
}

func (d *copiedFiles) Remove(name string) error {
	return os.Remove(schemaFile(d.dir, name))
}

func (d *copiedFiles) Builder(systemSchemas ...any) (*schema.Builder, error) {
	return schema.NewBuilderFromDir(d.dir, systemSchemas...)
}

func (d *copiedFiles) Commit(context.Context, *db.Changes) error {
	backup := d.dir + "_backup"
	if err := os.Rename(d.current, backup); err != nil {
		return err
	}

	if err := os.Rename(d.dir, d.current); err != nil {
		if e := os.Rename(backup, d.current); e != nil {
			d.exchanged = true
			return fmt.Errorf("%w; the current schemas are in %s: %w", err, backup, e)
		}
		return err
	}
	d.exchanged = true

	if err := os.Rename(backup, d.dir); err != nil {
		return err
	}
	d.committed = true

	return nil
}

func (d *copiedFiles) Rollback(context.Context, error) error {
	if !d.exchanged {
		// Nothing was changed, so the copy is not needed as a backup.
		_ = os.RemoveAll(d.dir)
		return nil
	}
	if !d.committed {
		return nil
	}

	if err := os.RemoveAll(d.current); err != nil {
		return err
	}

	return os.Rename(d.dir, d.current)
}

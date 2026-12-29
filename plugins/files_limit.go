package plugins

import (
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastschema/qjs"
)

// runtimeOption returns the options of all runtimes of the plugin.
func (p *Plugin) runtimeOption(limit time.Duration) qjs.Option {
	option := qjs.Option{
		CWD:              p.app.Dir(),
		QuickJSWasmBytes: p.wasmBytes,
		MaxExecutionTime: int(limit.Milliseconds()),
	}
	if p.access.restrictFiles {
		option.FS = ownFiles{
			path: path.Clean(filepath.ToSlash(p.dir)),
			dir:  filepath.Join(p.app.Dir(), p.dir),
		}
	}

	return option
}

// ownFiles is a file system that only has the directory of a plugin. The directory keeps
// its path in the app, because imports and the file of the plugin use it.
type ownFiles struct {
	path string // such as data/plugins/hello
	dir  string // of the server
}

func (f ownFiles) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}

	if name == f.path || strings.HasPrefix(name, f.path+"/") {
		inside := strings.TrimPrefix(strings.TrimPrefix(name, f.path), "/")
		// Links that lead out of the directory are refused.
		file, err := os.OpenInRoot(f.dir, filepath.FromSlash(path.Clean(inside)))
		if err != nil {
			return nil, err
		}

		return readOnlyFile{file}, nil
	}

	if name == "." {
		return &parentDir{name: name, child: strings.Split(f.path, "/")[0]}, nil
	}
	if rest, ok := strings.CutPrefix(f.path, name+"/"); ok {
		return &parentDir{name: path.Base(name), child: strings.Split(rest, "/")[0]}, nil
	}

	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// readOnlyFile hides the other methods of a file, such as the ones that change it.
type readOnlyFile struct{ file *os.File }

func (f readOnlyFile) Stat() (fs.FileInfo, error)                { return f.file.Stat() }
func (f readOnlyFile) Read(b []byte) (int, error)                { return f.file.Read(b) }
func (f readOnlyFile) ReadAt(b []byte, off int64) (int, error)   { return f.file.ReadAt(b, off) }
func (f readOnlyFile) Seek(off int64, whence int) (int64, error) { return f.file.Seek(off, whence) }
func (f readOnlyFile) ReadDir(n int) ([]fs.DirEntry, error)      { return f.file.ReadDir(n) }
func (f readOnlyFile) Close() error                              { return f.file.Close() }

// parentDir is a directory above the one of the plugin. It has one entry, so the names of
// other files and plugins are not visible.
type parentDir struct {
	name, child string
	read        bool
}

func (d *parentDir) Stat() (fs.FileInfo, error) { return dirInfo(d.name), nil }
func (d *parentDir) Close() error               { return nil }
func (d *parentDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: fs.ErrInvalid}
}

func (d *parentDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if d.read {
		if n > 0 {
			return nil, io.EOF
		}
		return nil, nil
	}
	d.read = true

	return []fs.DirEntry{fs.FileInfoToDirEntry(dirInfo(d.child))}, nil
}

// dirInfo is the name of a directory.
type dirInfo string

func (i dirInfo) Name() string     { return string(i) }
func (dirInfo) Size() int64        { return 0 }
func (dirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (dirInfo) ModTime() time.Time { return time.Time{} }
func (dirInfo) IsDir() bool        { return true }
func (dirInfo) Sys() any           { return nil }

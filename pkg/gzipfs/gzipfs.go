// Package gzipfs serves embedded files that are stored with gzip, for example app.js.gz,
// under their own name. The binary is smaller, and clients that support gzip get the
// stored data, so the server does not compress the files for each request.
package gzipfs

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const extension = ".gz"

// trailerSize is the size of the checksum and the length at the end of a gzip file.
const trailerSize = 8

// FS shows the files of another file system without the extension .gz. Files that are
// not compressed can be used as well.
type FS struct {
	files fs.FS
}

// New returns a file system for files, whose open files must support io.Seeker.
func New(files fs.FS) FS {
	return FS{files: files}
}

// Open opens a file by the name without .gz. Compressed files are of the type *File.
func (f FS) Open(name string) (fs.File, error) {
	file, err := f.files.Open(name)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return file, err
	}

	compressed, compressedErr := f.files.Open(name + extension)
	if compressedErr != nil {
		return nil, err
	}

	opened, openErr := newFile(compressed)
	if openErr != nil {
		_ = compressed.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: openErr}
	}

	return opened, nil
}

// ReadDir lists a directory with the names that Open accepts.
func (f FS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(f.files, name)
	if err != nil {
		return nil, err
	}

	for i, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), extension) {
			entries[i] = dirEntry{DirEntry: entry, fs: f, dir: name}
		}
	}

	return entries, nil
}

// HTTP returns the file system for an HTTP server. Unlike with http.FS, the server can
// get the *File and send the compressed data.
func (f FS) HTTP() http.FileSystem {
	return httpFS{FS: f, plain: http.FS(f.files)}
}

type httpFS struct {
	FS

	plain http.FileSystem
}

func (f httpFS) Open(name string) (http.File, error) {
	file, err := f.plain.Open(name)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return file, err
	}

	// The plain file does not exist, so this can only be a compressed one.
	if compressed, _ := f.FS.Open(strings.TrimPrefix(name, "/")); compressed != nil {
		if opened, ok := compressed.(http.File); ok {
			return opened, nil
		}
	}

	return nil, err
}

type dirEntry struct {
	fs.DirEntry

	fs  FS
	dir string
}

func (e dirEntry) Name() string { return strings.TrimSuffix(e.DirEntry.Name(), extension) }

func (e dirEntry) Info() (fs.FileInfo, error) { return fs.Stat(e.fs, path.Join(e.dir, e.Name())) }

// File is a file that is stored with gzip. Reading it returns the original content.
type File struct {
	compressed     fs.File // nil after Compressed or Close
	compressedSize int64
	info           fileInfo
	checksum       uint32
	content        *bytes.Reader // nil until it is needed
}

func newFile(compressed fs.File) (*File, error) {
	info, err := compressed.Stat()
	if err != nil {
		return nil, err
	}

	seeker, ok := compressed.(io.ReadSeeker)
	if !ok {
		return nil, errors.New("the compressed file does not support seeking")
	}
	var trailer [trailerSize]byte
	_, seekErr := seeker.Seek(-trailerSize, io.SeekEnd)
	_, readErr := io.ReadFull(seeker, trailer[:])
	_, resetErr := seeker.Seek(0, io.SeekStart)
	if err := errors.Join(seekErr, readErr, resetErr); err != nil {
		return nil, err
	}

	return &File{
		compressed:     compressed,
		compressedSize: info.Size(),
		checksum:       binary.LittleEndian.Uint32(trailer[:4]),
		info:           fileInfo{FileInfo: info, size: int64(binary.LittleEndian.Uint32(trailer[4:]))},
	}, nil
}

// Checksum returns the CRC-32 (IEEE) of the original content without reading it.
func (f *File) Checksum() uint32 { return f.checksum }

// Compressed returns the stored data and its size. The caller has to close it, and
// cannot read the File afterwards.
func (f *File) Compressed() (io.ReadCloser, int64, error) {
	if f.compressed == nil || f.content != nil {
		return nil, 0, fs.ErrClosed
	}
	compressed := f.compressed
	f.compressed = nil

	return compressed, f.compressedSize, nil
}

func (f *File) load() error {
	if f.content != nil {
		return nil
	}
	if f.compressed == nil {
		return fs.ErrClosed
	}

	reader, err := gzip.NewReader(f.compressed)
	if err != nil {
		return err
	}
	content := bytes.NewBuffer(make([]byte, 0, f.info.size+bytes.MinRead))
	if _, err := content.ReadFrom(reader); err != nil {
		return err
	}
	f.content = bytes.NewReader(content.Bytes())

	return nil
}

func (f *File) Read(p []byte) (int, error) {
	if err := f.load(); err != nil {
		return 0, err
	}

	return f.content.Read(p)
}

func (f *File) Seek(offset int64, whence int) (int64, error) {
	if err := f.load(); err != nil {
		return 0, err
	}

	return f.content.Seek(offset, whence)
}

func (f *File) Stat() (fs.FileInfo, error) { return f.info, nil }

// Readdir fails, because only files are compressed.
func (f *File) Readdir(int) ([]fs.FileInfo, error) {
	return nil, &fs.PathError{Op: "readdir", Path: f.info.Name(), Err: errors.New("not a directory")}
}

func (f *File) Close() error {
	f.content = nil
	if f.compressed == nil {
		return nil
	}
	compressed := f.compressed
	f.compressed = nil

	return compressed.Close()
}

type fileInfo struct {
	fs.FileInfo

	size int64
}

func (i fileInfo) Name() string { return strings.TrimSuffix(i.FileInfo.Name(), extension) }

func (i fileInfo) Size() int64 { return i.size }

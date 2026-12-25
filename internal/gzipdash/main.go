// Command gzipdash copies the dash to the directory dash-gzip and compresses its scripts
// and styles. Builds with the tag gzipdash embed this copy, see .goreleaser.yaml. Run it
// in the root of the repository.
package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	source = "dash"
	target = "dash-gzip"
)

func main() {
	if err := run(source, target); err != nil {
		fmt.Fprintln(os.Stderr, "gzipdash:", err)
		os.Exit(1)
	}
}

func run(source, target string) error {
	// Files of an older dash must not stay in the copy.
	if err := os.RemoveAll(target); err != nil {
		return err
	}

	files := os.DirFS(source)

	return fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		copied := filepath.Join(target, source, name)
		if entry.IsDir() {
			return os.MkdirAll(copied, 0o755)
		}

		content, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}

		if ext := filepath.Ext(name); ext == ".js" || ext == ".css" {
			copied += ".gz"
			if content, err = compress(content); err != nil {
				return err
			}
		}

		return os.WriteFile(copied, content, 0o600)
	})
}

func compress(content []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err == nil {
		_, err = writer.Write(content)
		err = errors.Join(err, writer.Close())
	}

	return compressed.Bytes(), err
}

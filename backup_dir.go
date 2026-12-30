package fastschema

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// dirsOverlap reports whether one directory is in the other one, or whether a link in the
// second one leads to the first one. Paths are not compared, because a directory can have
// several.
func dirsOverlap(dir, disk string) (bool, error) {
	if _, err := os.Stat(disk); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(disk, 0755); err != nil {
			return false, err
		}
	}
	if inside, err := isInside(dir, disk); err != nil || inside {
		return inside, err
	}
	if inside, err := isInside(disk, dir); err != nil || inside {
		return inside, err
	}

	return hasLinkTo(disk, dir)
}

// isInside reports whether the directory is the parent, or somewhere in it.
func isInside(dir, parent string) (bool, error) {
	wanted, err := os.Stat(parent)
	if err != nil {
		return false, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return false, err
	}
	if dir, err = followLinks(dir); err != nil {
		return false, err
	}
	for {
		stat, err := os.Stat(dir)
		if err != nil {
			return false, err
		}
		if os.SameFile(stat, wanted) {
			return true, nil
		}
		next := filepath.Dir(dir)
		if next == dir {
			return false, nil
		}
		dir = next
	}
}

// maxLinks is for links that lead to each other.
const maxLinks = 100

// followLinks returns the path without links. Unlike filepath.EvalSymlinks, it also follows
// the junctions of Windows.
func followLinks(path string) (string, error) {
	separator := string(filepath.Separator)
	root := filepath.VolumeName(path) + separator
	current, left := root, strings.Split(strings.TrimPrefix(path, root), separator)
	for links := 0; len(left) > 0; {
		next := filepath.Join(current, left[0])
		left = left[1:]
		target, err := os.Readlink(next)
		if err != nil { // It is no link.
			current = next
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("%s has too many links", path)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(current, target)
		}
		root = filepath.VolumeName(target) + separator
		current, left = root, append(strings.Split(strings.TrimPrefix(filepath.Clean(target), root), separator), left...)
	}

	return current, nil
}

// maxLinkEntries limits how many entries of a disk are read at the start.
const maxLinkEntries = 10_000

// hasLinkTo looks for a link directly in the root of a disk. Uploads create no links.
func hasLinkTo(disk, dir string) (bool, error) {
	root, err := os.Open(disk)
	if err != nil {
		return false, err
	}
	defer root.Close()
	entries, err := root.ReadDir(maxLinkEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() || entry.Type().IsDir() {
			continue
		}
		link := filepath.Join(disk, entry.Name())
		if stat, err := os.Stat(link); err != nil || !stat.IsDir() {
			continue
		}
		for _, pair := range [][2]string{{dir, link}, {link, dir}} {
			if inside, err := isInside(pair[0], pair[1]); err != nil || inside {
				return inside, err
			}
		}
	}

	return false, nil
}

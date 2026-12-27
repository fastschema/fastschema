package rclonefs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/fastschema/fastschema/fs"
)

// privateACLs do not let others than the owners of the object and of the bucket read a file.
var privateACLs = []string{"", "private", "bucket-owner-read", "bucket-owner-full-control"}

// checkPrivateDisks returns an error if the config of a private disk would publish it.
func checkPrivateDisks(configs []*fs.DiskConfig) error {
	for i, config := range configs {
		if !config.Private {
			continue
		}

		if config.Name == "" {
			return fmt.Errorf("the private disk %d has no name", i)
		}
		// The first disk with a name is used, which could be the public one.
		if slices.ContainsFunc(configs, func(c *fs.DiskConfig) bool { return c != config && c.Name == config.Name }) {
			return fmt.Errorf("the name of the private disk [%s] is used twice", config.Name)
		}
		if config.PublicPath != "" {
			return fmt.Errorf("the disk [%s] cannot be private and have a public_path", config.Name)
		}

		for option, acl := range map[string]string{"acl": config.ACL, "bucket_acl": config.BucketACL} {
			if !slices.Contains(privateACLs, acl) {
				return fmt.Errorf("the disk [%s] cannot be private and have the %s %q", config.Name, option, acl)
			}
		}
	}

	return nil
}

// checkPublishedRoots returns an error if a private disk is in the directory of a disk
// whose files are served at a public path.
func checkPublishedRoots(disks []fs.Disk) error {
	for _, private := range disks {
		local, ok := private.(*RcloneLocal)
		if !ok || !local.config.Private {
			continue
		}

		for _, published := range disks {
			if published.LocalPublicPath() == "" {
				continue
			}

			inside, err := isInside(local.Root(), published.Root())
			if err != nil {
				return err
			}
			if inside {
				return fmt.Errorf(
					"the private disk [%s] is in the directory of the disk [%s], which is public",
					private.Name(), published.Name(),
				)
			}
		}
	}

	return nil
}

// isInside reports whether dir is parent or a directory in it. Both must exist. Different
// paths can lead to the same directory, so it compares the directories.
func isInside(dir, parent string) (bool, error) {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return false, err
	}

	if dir, err = filepath.Abs(dir); err != nil {
		return false, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return false, err
	}

	for {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, parentInfo) {
			return true, nil
		}

		// EvalSymlinks does not follow the junctions of Windows.
		if target, err := os.Readlink(dir); err == nil && filepath.IsAbs(target) {
			if inside, err := isInside(target, parent); err != nil || inside {
				return inside, err
			}
		}

		next := filepath.Dir(dir)
		if next == dir {
			return false, nil
		}
		dir = next
	}
}

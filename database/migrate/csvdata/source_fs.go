package csvdata

import (
	"context"
	"io/fs"
	"os"
	"strings"
)

// SourceFS customizes file discovery and symbolic-link handling for disk-backed sources.
type SourceFS interface {
	fs.FS
	WalkDir(context.Context, fs.WalkDirFunc) error
	OpenLink(context.Context, string) (fs.File, error)
}

// DiskFS is a source rooted at a directory on disk, which exec transformers
// run in and read their inputs from.
type DiskFS interface {
	fs.FS
	Dir() string
}

// Disk exposes an open root as a DiskFS that walks every file under it. The
// caller closes root.
func Disk(root *os.Root) fs.FS { return disk{FS: root.FS(), root: root} }

type disk struct {
	fs.FS
	root *os.Root
}

func (d disk) Dir() string { return d.root.Name() }

// walkSources walks root with its own discovery when it is a SourceFS.
func walkSources(ctx context.Context, root fs.FS, visit fs.WalkDirFunc) error {
	if source, ok := root.(SourceFS); ok {
		return source.WalkDir(ctx, visit)
	}
	return fs.WalkDir(root, ".", visit)
}

func discoverSources(ctx context.Context, root fs.FS) (map[string]fs.FileMode, error) {
	files := make(map[string]fs.FileMode)
	visit := func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return fs.SkipDir
		}
		if !entry.IsDir() && (IsConfigPath(name) || strings.HasSuffix(name, ".csv")) {
			files[name] = entry.Type()
		}
		return nil
	}
	return files, walkSources(ctx, root, visit)
}

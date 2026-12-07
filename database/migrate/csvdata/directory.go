package csvdata

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons-db/git"
)

// Directory exposes an open disk root as a Git-aware CSV source. The caller closes root.
func Directory(root *os.Root) fs.FS {
	return directory{FS: root.FS(), root: root}
}

type directory struct {
	fs.FS
	root *os.Root
}

func (d directory) walk(ctx context.Context, visit fs.WalkDirFunc) error {
	absolute, err := filepath.Abs(d.root.Name())
	if err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return err
	}
	return git.WalkDir(ctx, canonical, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(canonical, name)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(relative), entry, nil)
	})
}

func (d directory) openLink(ctx context.Context, name string) (_ fs.File, returnErr error) {
	absolute, err := filepath.Abs(d.root.Name())
	if err != nil {
		return nil, err
	}
	link := filepath.Join(absolute, filepath.FromSlash(name))
	repository, err := git.Discover(ctx, git.DiscoverOptions{Path: filepath.Dir(link)})
	boundary := repository.Root
	if errors.Is(err, git.ErrNotRepository) {
		boundary, err = filepath.EvalSymlinks(absolute)
	}
	if err != nil {
		return nil, err
	}
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return nil, fmt.Errorf("resolve CSV source %s: %w", name, err)
	}
	relative, err := filepath.Rel(boundary, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, fmt.Errorf("CSV source %s resolves outside %s", name, boundary)
	}
	root, err := os.OpenRoot(boundary)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
	info, err := root.Stat(relative)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("CSV source %s is not a regular file", name)
	}
	return root.Open(relative)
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
	if disk, ok := root.(directory); ok {
		return files, disk.walk(ctx, visit)
	}
	return files, fs.WalkDir(root, ".", visit)
}

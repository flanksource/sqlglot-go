// Package csvsource adapts a CLI directory to a Git-aware CSV migration source.
package csvsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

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

// Dir is the directory exec transformers run in.
func (d directory) Dir() string { return d.root.Name() }

func (d directory) WalkDir(ctx context.Context, visit fs.WalkDirFunc) error {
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

func (d directory) OpenLink(ctx context.Context, name string) (_ fs.File, returnErr error) {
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

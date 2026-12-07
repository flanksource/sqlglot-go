package csvdata

import (
	"context"
	"io/fs"
	"strings"
)

// SourceFS customizes file discovery and symbolic-link handling for disk-backed sources.
type SourceFS interface {
	fs.FS
	WalkDir(context.Context, fs.WalkDirFunc) error
	OpenLink(context.Context, string) (fs.File, error)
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
	if source, ok := root.(SourceFS); ok {
		return files, source.WalkDir(ctx, visit)
	}
	return files, fs.WalkDir(root, ".", visit)
}

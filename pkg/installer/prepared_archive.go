package installer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/types"
)

func (i *Installer) installPreparedArchive(ctx context.Context, preparer manager.ArchivePreparer, archive string, resolution *types.Resolution, t *task.Task) (string, error) {
	pkg := resolution.Package
	t.SetDescription("Installing package dependencies")

	cleanup := NewCleanupManager(i.options.Debug, i.shouldSkipCleanup(), t)
	cleanup.AddFile(archive)
	defer cleanup.GetCleanupFunc()()

	if err := os.MkdirAll(i.options.AppDir, 0755); err != nil {
		return "", fmt.Errorf("create application directory: %w", err)
	}
	stage, err := os.MkdirTemp(i.options.AppDir, "."+pkg.Name+"-")
	if err != nil {
		return "", fmt.Errorf("create staging directory for %s: %w", pkg.Name, err)
	}
	cleanup.AddDirectory(stage)

	if err := preparer.PrepareArchive(ctx, resolution, archive, stage); err != nil {
		return "", err
	}
	if err := os.Chmod(stage, 0755); err != nil {
		return "", fmt.Errorf("set permissions on %s application directory: %w", pkg.Name, err)
	}

	if err := i.checkExtraFilesBeforeReplacement(pkg, resolution.Version); err != nil {
		return "", err
	}
	target := filepath.Join(i.options.AppDir, pkg.FolderName(resolution.Version))
	if err := i.moveSingleDirectory(stage, target, t); err != nil {
		return "", err
	}
	return target, nil
}

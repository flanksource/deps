package webassets

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/flanksource/deps/pkg/config"
	"github.com/flanksource/deps/pkg/installer"
	"github.com/flanksource/deps/pkg/projectenv"
)

func (o Options) ctx() context.Context {
	if o.Context != nil {
		return o.Context
	}
	return context.Background()
}

func (o Options) projectOptions() projectenv.Options {
	if o.Config == nil {
		o.Config = config.GetGlobalRegistry()
	}
	if o.Installer.AppDir == "" {
		defaults := installer.DefaultOptions()
		o.Installer.AppDir = defaults.AppDir
		o.Installer.BinDir = cmp.Or(o.Installer.BinDir, defaults.BinDir)
		o.Installer.TmpDir = cmp.Or(o.Installer.TmpDir, defaults.TmpDir)
		o.Installer.Timeout = cmp.Or(o.Installer.Timeout, defaults.Timeout)
		o.Installer.StrictChecksum = defaults.StrictChecksum
	}
	return projectenv.Options{Directory: o.Directory, Config: o.Config, Installer: o.Installer, Output: o.Output}
}

func (o Options) packageManager(ctx context.Context, name string) (projectenv.Tool, projectenv.Environment, error) {
	result, err := projectenv.NodeTools(ctx, o.projectOptions(), name)
	if err != nil {
		return projectenv.Tool{}, projectenv.Environment{}, err
	}
	return result.Tools[len(result.Tools)-1], result.Environment, nil
}

func toolOutput(ctx context.Context, binary string, env []string, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("%s %s: %w\n%s%s", filepath.Base(binary), args[0], err, out, exit.Stderr)
		}
		return nil, fmt.Errorf("%s %s: %w", filepath.Base(binary), args[0], err)
	}
	return out, nil
}

func commandDirectory(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	return filepath.Abs(dir)
}

package projectenv

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/installer"
	"github.com/flanksource/deps/pkg/types"
	depsversion "github.com/flanksource/deps/pkg/version"
)

var (
	plainVersion = regexp.MustCompile(`(?m)^v?(\d+\.\d+\.\d+(?:-[\w.-]+)?)\s*$`)
	versionPath  = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]*$`)
)

type toolSpec struct {
	name       string
	registry   string
	binary     string
	constraint string
	pattern    *regexp.Regexp
	args       []string
	// dir is where the version probe runs; Go reports the toolchain its
	// GOTOOLCHAIN=auto switching selects for the project there.
	dir string
}

// versionedDir is the deps convention for a versioned directory install,
// {appDir}/{name}{version} (types.Package.FolderName with VersionedFolder).
func (s *setup) versionedDir(registry, version string) string {
	return filepath.Join(s.Installer.AppDir, types.Package{Name: registry, VersionedFolder: true}.FolderName(version))
}

func (s *setup) tool(ctx context.Context, spec toolSpec) (Tool, error) {
	if spec.binary == "" {
		spec.binary = spec.name
	}
	constraint, err := depsversion.ParseConstraint(spec.constraint)
	if err != nil {
		return Tool{}, fmt.Errorf("%s version requirement: %w", spec.name, err)
	}
	if !s.Installer.Force {
		if existing, ok, err := s.findTool(ctx, spec, constraint); ok || err != nil {
			return existing, err
		}
	}
	if spec.registry == "" {
		return Tool{}, fmt.Errorf("no compatible %s on PATH (requires %s)", spec.name, constraint)
	}
	return s.installTool(ctx, spec, constraint)
}

func (s *setup) findTool(ctx context.Context, spec toolSpec, constraint depsversion.Constraint) (Tool, bool, error) {
	paths := filepath.SplitList(s.result.Environment.Path(os.Environ()))
	var versions []string
	if spec.registry != "" {
		entries, err := os.ReadDir(s.Installer.AppDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Tool{}, false, err
		}
		for _, entry := range entries {
			version, ok := strings.CutPrefix(entry.Name(), spec.registry)
			if ok && entry.IsDir() && versionPath.MatchString(version) && constraint.Check(version) {
				versions = append(versions, version)
			}
		}
	}
	if len(versions) != 0 {
		sorted, err := depsversion.SortVersionsDescending(versions)
		if err != nil {
			return Tool{}, false, err
		}
		versions = sorted
	}
	for _, version := range versions {
		paths = append(paths, filepath.Join(s.versionedDir(spec.registry, version), "bin"))
	}
	for _, dir := range slices.Compact(paths) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, spec.binary)
		if !isExecutable(path) {
			continue
		}
		tool, err := s.probe(ctx, spec, path)
		if err == nil && constraint.Check(tool.Version) {
			return tool, true, nil
		}
		if ctx.Err() != nil {
			return Tool{}, false, ctx.Err()
		}
	}
	return Tool{}, false, nil
}

func (s *setup) installTool(ctx context.Context, spec toolSpec, constraint depsversion.Constraint) (Tool, error) {
	if s.Config == nil {
		return Tool{}, fmt.Errorf("cannot install %s without a deps registry", spec.name)
	}
	requested := spec.constraint
	if requested == "" || requested == "*" {
		requested = "stable"
		if spec.registry == "gradle" || spec.registry == "uv" {
			requested = "latest"
		}
	}
	inst := s.installer(s.Installer.AppDir, s.Config, false)
	preview, err := inst.Preview(spec.registry, requested, &task.Task{})
	if err != nil {
		return Tool{}, err
	}
	resolved := depsversion.Normalize(preview.DisplayVersion())
	if !versionPath.MatchString(resolved) {
		return Tool{}, fmt.Errorf("%s did not resolve to a concrete version (%s)", spec.registry, resolved)
	}
	return s.publishTool(ctx, spec, resolved, constraint, func(stage string) error {
		cfg := s.Config
		if spec.name == "mvn" || spec.name == "gradle" {
			// These launchers need the JDK selected for this project during verification.
			copy := *cfg
			copy.Registry = map[string]types.Package{spec.registry: preview.Package}
			pkg := copy.Registry[spec.registry]
			pkg.VersionCommand = ""
			copy.Registry[spec.registry] = pkg
			cfg = &copy
		}
		_, err := s.installer(stage, cfg, true).InstallWithResult(spec.registry, resolved, &task.Task{})
		return err
	})
}

func (s *setup) publishTool(ctx context.Context, spec toolSpec, resolved string, constraint depsversion.Constraint, install func(string) error) (Tool, error) {
	root := s.Installer.AppDir
	if err := os.MkdirAll(root, 0755); err != nil {
		return Tool{}, err
	}
	target := s.versionedDir(spec.registry, resolved)
	targetBinary := filepath.Join(target, "bin", spec.binary)
	stage, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return Tool{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := install(stage); err != nil {
		return Tool{}, fmt.Errorf("install %s@%s: %w", spec.name, resolved, err)
	}
	if err := os.RemoveAll(filepath.Join(stage, "download")); err != nil {
		return Tool{}, fmt.Errorf("clean staged %s download: %w", spec.name, err)
	}
	tool, err := s.probe(ctx, spec, filepath.Join(stage, "bin", spec.binary))
	if err != nil {
		return Tool{}, err
	}
	if !constraint.Check(tool.Version) {
		return Tool{}, fmt.Errorf("installed %s version %s does not satisfy %s", spec.name, tool.Version, constraint)
	}
	if err := os.Rename(stage, target); err != nil {
		if existing, probeErr := s.probe(ctx, spec, targetBinary); probeErr == nil && existing.Version == tool.Version {
			return existing, nil
		}
		return Tool{}, fmt.Errorf("publish verified %s in %s: %w", spec.name, target, err)
	}
	tool.Path = targetBinary
	if tool.home != "" {
		relative, err := filepath.Rel(stage, tool.home)
		if err != nil {
			return Tool{}, err
		}
		tool.home = filepath.Join(target, relative)
	}
	return tool, nil
}

func (s *setup) installer(root string, config *types.DepsConfig, force bool) *installer.Installer {
	return installer.NewWithConfig(config, func(options *installer.InstallOptions) {
		*options = s.Installer
		options.BinDir = filepath.Join(root, "bin")
		options.AppDir = filepath.Join(root, "apps")
		if force {
			options.TmpDir = filepath.Join(root, "download")
		}
		options.Force = force
		options.Progress = false
	})
}

func (s *setup) probe(ctx context.Context, spec toolSpec, binary string) (Tool, error) {
	args := spec.args
	if args == nil {
		args = []string{"--version"}
	}
	dir := spec.dir
	if dir == "" {
		dir = "/"
	}
	command := s.command(ctx, dir, binary, args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return Tool{}, fmt.Errorf("check %s version at %s: %w: %s", spec.name, binary, err, strings.TrimSpace(string(output)))
	}
	pattern := spec.pattern
	if pattern == nil {
		pattern = plainVersion
	}
	match := pattern.FindStringSubmatch(string(output))
	if len(match) != 2 {
		return Tool{}, fmt.Errorf("cannot read %s version at %s from %q", spec.name, binary, strings.TrimSpace(string(output)))
	}
	tool := Tool{Name: spec.name, Version: match[1], Path: binary}
	if spec.name == "java" {
		tool.Version = strings.ReplaceAll(tool.Version, "_", ".")
		tool.home, err = javaHome(binary, string(output))
		if err != nil {
			return Tool{}, err
		}
	}
	return tool, nil
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0
}

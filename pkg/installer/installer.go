package installer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/flanksource/clicky/task"
	flanksourceContext "github.com/flanksource/commons/context"
	"github.com/flanksource/deps/pkg/config"
	"github.com/flanksource/deps/pkg/download"
	"github.com/flanksource/deps/pkg/extract"
	"github.com/flanksource/deps/pkg/manager"
	_ "github.com/flanksource/deps/pkg/manager/apache"    // Register apache manager
	_ "github.com/flanksource/deps/pkg/manager/direct"    // Register direct manager
	_ "github.com/flanksource/deps/pkg/manager/github"    // Register github managers
	_ "github.com/flanksource/deps/pkg/manager/gitlab"    // Register gitlab manager
	_ "github.com/flanksource/deps/pkg/manager/golang"    // Register golang manager
	_ "github.com/flanksource/deps/pkg/manager/maven"     // Register maven manager
	_ "github.com/flanksource/deps/pkg/manager/npm"       // Register npm manager
	_ "github.com/flanksource/deps/pkg/manager/omnitruck" // Register omnitruck manager
	_ "github.com/flanksource/deps/pkg/manager/url"       // Register url manager
	"github.com/flanksource/deps/pkg/pipeline"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/plugin"
	_ "github.com/flanksource/deps/pkg/plugin/builtin" // Register built-in plugins
	"github.com/flanksource/deps/pkg/system"
	"github.com/flanksource/deps/pkg/types"
	"github.com/flanksource/deps/pkg/utils"
	versionpkg "github.com/flanksource/deps/pkg/version"
	"github.com/flanksource/gomplate/v4"
)

// ToolSpec represents a tool with optional asset hint and version, written as
// name[#asset][@version][+immutable].
type ToolSpec struct {
	Name    string
	Profile string
	// Asset selects the GitHub release asset by exact name or prefix, e.g. "opensearch"
	// in "flanksource/mission-control-plugins#opensearch@v1.8.0".
	Asset   string
	Version string
	// Immutable only installs a GitHub release marked immutable. Always on for commit versions.
	Immutable bool
}

const immutableSuffix = "+immutable"

// DownloadResult holds information about a completed download
type DownloadResult struct {
	ChecksumUsed    string
	ChecksumType    string
	ChecksumSources []string
}

// Installer handles package installation with unified API
type Installer struct {
	managers   *manager.Registry
	plugins    *plugin.Registry
	options    InstallOptions
	depsConfig *types.DepsConfig
}

func (i Installer) GetOptions() InstallOptions {
	return i.options
}

// New creates a new installer with the given options
func New(opts ...InstallOption) *Installer {
	options := DefaultOptions()
	for _, opt := range opts {
		opt(&options)
	}

	return &Installer{
		managers:   NewManagerRegistry(),
		plugins:    GetPluginRegistry(),
		options:    options,
		depsConfig: nil, // Will be set via WithDepsConfig
	}
}

// NewWithConfig creates a new installer with the given options and config
func NewWithConfig(depsConfig *types.DepsConfig, opts ...InstallOption) *Installer {
	options := DefaultOptions()
	for _, opt := range opts {
		opt(&options)
	}

	return &Installer{
		managers:   NewManagerRegistry(),
		plugins:    GetPluginRegistry(),
		options:    options,
		depsConfig: depsConfig,
	}
}

// shouldSkipCleanup returns true if temporary files should be preserved
// This happens when the user specified a custom tmp-dir (different from os.TempDir())
func (i *Installer) shouldSkipCleanup() bool {
	return i.options.TmpDir != os.TempDir()
}

// getPlatform returns the target platform, respecting instance-specific overrides
func (i *Installer) getPlatform() platform.Platform {
	plat := platform.Current()
	if i.options.OSOverride != "" {
		plat.OS = i.options.OSOverride
	}
	if i.options.ArchOverride != "" {
		plat.Arch = i.options.ArchOverride
	}
	return plat
}

// ParseToolSpec parses name[#asset][@version][+immutable], e.g.
// "flanksource/mission-control-plugins#opensearch@v1.8.0+immutable".
func ParseToolSpec(spec string) (ToolSpec, error) {
	withoutSuffix, immutable := strings.CutSuffix(spec, immutableSuffix)
	nameAndAsset, version, hasVersion := strings.Cut(withoutSuffix, "@")
	name, asset, hasAsset := strings.Cut(nameAndAsset, "#")
	switch {
	case name == "":
		return ToolSpec{}, fmt.Errorf("invalid tool spec %q: empty package name", spec)
	case hasAsset && asset == "":
		return ToolSpec{}, fmt.Errorf("invalid tool spec %q: empty asset hint after #", spec)
	case hasVersion && version == "":
		return ToolSpec{}, fmt.Errorf("invalid tool spec %q: empty version after @", spec)
	case strings.Contains(version, "@"):
		return ToolSpec{}, fmt.Errorf("invalid tool spec %q: more than one @version", spec)
	}
	return ToolSpec{Name: name, Asset: asset, Version: version, Immutable: immutable}, nil
}

// ParseTools parses tool specifications from string arguments
func ParseTools(args []string) ([]ToolSpec, error) {
	var tools []ToolSpec
	for _, arg := range args {
		tool, err := ParseToolSpec(arg)
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// parseToolArg parses a library caller's name, which may carry #asset[@version][+immutable],
// together with a separately passed version, which may carry +immutable.
func parseToolArg(name, version string) (ToolSpec, error) {
	tool, err := ParseToolSpec(name)
	if err != nil {
		return ToolSpec{}, err
	}
	version, immutable := strings.CutSuffix(version, immutableSuffix)
	tool.Immutable = tool.Immutable || immutable
	if version != "" {
		if tool.Version != "" && tool.Version != version {
			return ToolSpec{}, fmt.Errorf("conflicting versions for %s: %q in the name and %q passed separately", tool.Name, tool.Version, version)
		}
		tool.Version = version
	}
	return tool, nil
}

// Install installs a single tool with task progress tracking. name may carry an asset
// hint: "owner/repo#asset".
func (i *Installer) Install(name, version string, t *task.Task) error {
	_, err := i.InstallWithResult(name, version, t)
	return err
}

// InstallWithResult installs a single tool and returns detailed installation result. name
// may carry an asset hint: "owner/repo#asset".
func (i *Installer) InstallWithResult(name, version string, t *task.Task) (result *types.InstallResult, err error) {
	if t != nil {
		defer func() {
			if err != nil {
				t.Errorf("%v", err)
				t.Failed()
			} else {
				t.Success()
			}
		}()
	}

	tool, err := parseToolArg(name, version)
	if err != nil {
		return &types.InstallResult{Status: types.InstallStatusFailed, Error: err}, err
	}
	tools, err := i.resolveTools([]ToolSpec{tool})
	if err != nil {
		return &types.InstallResult{Status: types.InstallStatusFailed, Error: err}, err
	}
	result, err = i.installToolWithResult(tools[0], t)
	if err != nil {
		return result, err
	}
	for _, member := range tools[1:] {
		if err := i.installTool(member, t); err != nil {
			result.Status = types.InstallStatusFailed
			result.Error = fmt.Errorf("install %s for %s: %w", member.Name, name, err)
			return result, result.Error
		}
	}
	return result, nil
}

// forTool returns the installer to use for tool: its asset hint becomes the only asset
// filter and +immutable requires an immutable release, without changing the shared installer.
func (i *Installer) forTool(tool ToolSpec) (*Installer, error) {
	if tool.Asset == "" && !tool.Immutable {
		return i, nil
	}
	scoped := *i
	if tool.Asset != "" {
		if len(i.options.AssetFilters) > 0 {
			return nil, fmt.Errorf("%s#%s: use either the #asset hint or --asset, not both", tool.Name, tool.Asset)
		}
		scoped.options.AssetFilters = []string{tool.Asset}
	}
	scoped.options.requireImmutable = tool.Immutable
	return &scoped, nil
}

// lookupPackage finds the registry package for name, or builds one for an owner/repo name.
func (i *Installer) lookupPackage(name string) (string, types.Package, error) {
	if i.depsConfig != nil {
		if pkg, exists := i.depsConfig.Registry[name]; exists {
			return name, pkg, nil
		}
	}
	if isGitHubRepoPattern(name) {
		pkg := createGitHubPackage(name)
		return pkg.Name, pkg, nil
	}
	return "", types.Package{}, fmt.Errorf("tool %s not found in registry - please add it to deps.yaml registry section", name)
}

// InstallMultiple installs multiple tools
func (i *Installer) InstallMultiple(tools []ToolSpec) error {
	// Start tasks for each tool
	for _, tool := range tools {
		t := tool // Capture for closure
		taskName := t.Name
		if t.Version != "" {
			taskName = fmt.Sprintf("%s@%s", t.Name, t.Version)
		}

		task.StartTask(taskName, func(ctx flanksourceContext.Context, task *task.Task) (interface{}, error) {
			if err := i.installTool(t, task); err != nil {
				return nil, fmt.Errorf("failed to install %s: %w", t.Name, err)
			}
			return nil, nil
		})
	}

	return nil
}

// InstallFromConfig installs all dependencies from deps.yaml
func (i *Installer) InstallFromConfig(t *task.Task) error {

	// Load global config (defaults + user)
	depsConfig := config.GetGlobalRegistry()

	if err := config.ValidateConfig(depsConfig); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// Try to load deps-lock.yaml for locked versions
	lockFile, lockErr := config.LoadLockFile("")
	if lockErr != nil {
		t.Debugf("No lock file found (%v), using version constraints from deps.yaml", lockErr)
	}

	// Create tasks for each dependency
	for name, constraint := range depsConfig.Dependencies {
		depName := name // Capture for closure
		depConstraint := constraint

		var version string
		var useNewPackageManager bool

		// Check if we have this dependency in the lock file
		if lockFile != nil {
			if lockEntry, exists := lockFile.Dependencies[depName]; exists {
				version = lockEntry.Version
				useNewPackageManager = true
			}
		}

		// If not in lock file, check if it's in the new registry format
		if version == "" {
			if _, exists := depsConfig.Registry[depName]; exists {
				// Use new package manager system
				useNewPackageManager = true
				// Version resolution will be done inside the task where we have access to logging
			}
		}

		// Create installation task
		taskName := depName
		if version != "" {
			taskName = fmt.Sprintf("%s@%s", depName, version)
		}

		task.StartTask(taskName, func(ctx flanksourceContext.Context, task *task.Task) (interface{}, error) {
			if useNewPackageManager {
				pkg := depsConfig.Registry[depName]
				requestedVersion := version
				if requestedVersion == "" {
					requestedVersion = depConstraint
				}
				if err := i.validateGitHubFilters(depName, pkg, requestedVersion); err != nil {
					return nil, err
				}

				return nil, i.installWithNewPackageManager(ctx.Context, depName, requestedVersion, pkg, task)
			} else {
				return nil, fmt.Errorf("dependency %s not found in registry - please add it to deps.yaml registry section", depName)
			}
		})
	}

	return nil
}

// installTool handles the installation of a single tool
func (i *Installer) installTool(tool ToolSpec, t *task.Task) error {
	_, err := i.installToolWithResult(tool, t)
	return err
}

// installToolWithResult handles the installation of a single tool and returns detailed result
func (i *Installer) installToolWithResult(tool ToolSpec, t *task.Task) (*types.InstallResult, error) {
	result := &types.InstallResult{
		Platform: i.getPlatform(),
		BinDir:   i.options.BinDir,
	}
	startTime := time.Now()

	scoped, err := i.forTool(tool)
	var name string
	var pkg types.Package
	if err == nil {
		name, pkg, err = scoped.lookupPackage(tool.Name)
	}
	if err != nil {
		result.Status = types.InstallStatusFailed
		result.Error = err
		return result, err
	}

	err = scoped.installWithNewPackageManagerWithResult(context.Background(), name, tool.Version, pkg, t, result)
	if err == nil {
		tool.Version = result.Version.Version
		err = scoped.installExtraFiles(tool, pkg)
	}
	if err != nil {
		result.Status = types.InstallStatusFailed
	}
	result.Duration = time.Since(startTime)
	result.Error = err
	return result, err
}

// isGitHubRepoPattern checks if a name matches owner/repo pattern
func isGitHubRepoPattern(name string) bool {
	// Pattern: owner/repo (contains slash but not :// for URLs)
	return strings.Contains(name, "/") &&
		!strings.Contains(name, "://") &&
		len(strings.Split(name, "/")) == 2
}

// createGitHubPackage creates a Package for a GitHub repo
func createGitHubPackage(repo string) types.Package {
	parts := strings.Split(repo, "/")
	name := parts[1]
	return types.Package{
		Name:    name, // repo name (e.g., "xq")
		Repo:    repo, // full owner/repo (e.g., "sibprogrammer/xq")
		Manager: "github_release",
		// Use multiple common asset patterns as fallbacks
		AssetPatterns: map[string]string{
			"*": "*{{.os}}*{{.arch}}*",
		},
	}
}

// installWithNewPackageManager installs using the new package manager system
func (i *Installer) installWithNewPackageManager(ctx context.Context, name, version string, pkg types.Package, t *task.Task) error {
	if err := i.validateGitHubFilters(name, pkg, version); err != nil {
		return err
	}
	// First check if there's a plugin that can handle this package
	if handler := i.plugins.FindHandler(name, pkg); handler != nil {
		pluginOpts := plugin.InstallOptions{
			BinDir:       i.options.BinDir,
			Force:        i.options.Force,
			SkipChecksum: i.options.SkipChecksum,
			Debug:        i.options.Debug,
			OSOverride:   i.options.OSOverride,
			ArchOverride: i.options.ArchOverride,
		}

		if err := handler.Install(flanksourceContext.NewContext(ctx), name, version, pkg, pluginOpts, t); err != nil {
			return fmt.Errorf("failed to install %s using plugin: %w", name, err)
		}
		return nil
	}

	preview, mgr, err := i.preparePackageInstallation(ctx, name, version, pkg, t)
	if err != nil {
		return err
	}
	if preview.AlreadyInstalled {
		return nil
	}

	return i.executePackageInstallation(ctx, name, pkg, preview, mgr, t, nil)
}

// installWithNewPackageManagerWithResult installs using the new package manager system and populates result
func (i *Installer) installWithNewPackageManagerWithResult(ctx context.Context, name, version string, pkg types.Package, t *task.Task, result *types.InstallResult) error {
	result.Package = pkg
	if err := i.validateGitHubFilters(name, pkg, version); err != nil {
		result.Status = types.InstallStatusFailed
		return err
	}

	// First check if there's a plugin that can handle this package
	if handler := i.plugins.FindHandler(name, pkg); handler != nil {
		pluginOpts := plugin.InstallOptions{
			BinDir:       i.options.BinDir,
			Force:        i.options.Force,
			SkipChecksum: i.options.SkipChecksum,
			Debug:        i.options.Debug,
			OSOverride:   i.options.OSOverride,
			ArchOverride: i.options.ArchOverride,
		}

		if err := handler.Install(flanksourceContext.NewContext(ctx), name, version, pkg, pluginOpts, t); err != nil {
			result.Status = types.InstallStatusFailed
			return fmt.Errorf("failed to install %s using plugin: %w", name, err)
		}
		result.Status = types.InstallStatusInstalled
		return nil
	}

	preview, mgr, err := i.preparePackageInstallation(ctx, name, version, pkg, t)
	if err != nil {
		result.Status = types.InstallStatusFailed
		return err
	}

	result.Version = types.Version{Version: preview.DisplayVersion()}

	if preview.AlreadyInstalled {
		result.Status = types.InstallStatusAlreadyInstalled
		return nil
	}

	return i.executePackageInstallation(ctx, name, pkg, preview, mgr, t, result)
}

// validateGitHubFilters rejects GitHub-release-only selection and pinning (asset/release
// filters, +immutable, commit versions) for packages not installed from a GitHub release.
func (i *Installer) validateGitHubFilters(name string, pkg types.Package, version string) error {
	var used []string
	if len(i.options.AssetFilters) > 0 {
		used = append(used, "--asset")
	}
	if len(i.options.ReleaseFilters) > 0 {
		used = append(used, "--release-filter")
	}
	if i.options.requireImmutable {
		used = append(used, immutableSuffix)
	}
	if versionpkg.IsCommitSHA(version) {
		used = append(used, "a commit version")
	}
	if len(used) == 0 {
		return nil
	}
	if pkg.Manager != "github_release" {
		return fmt.Errorf("%s: only supported by the github_release manager, got %s for %s", strings.Join(used, ", "), pkg.Manager, name)
	}
	if handler := i.plugins.FindHandler(name, pkg); handler != nil {
		return fmt.Errorf("%s: not supported by the %s plugin for %s", strings.Join(used, ", "), handler.Name(), name)
	}
	return nil
}

func (i *Installer) preparePackageInstallation(ctx context.Context, name, version string, pkg types.Package, t *task.Task) (*InstallPreview, manager.PackageManager, error) {
	mgr, err := i.managers.GetForPackage(pkg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get package manager for %s: %w", name, err)
	}

	t.Tracef("Install: selected package manager %s for package %s", mgr.Name(), name)

	preview, err := i.previewPackageInstallation(ctx, name, version, pkg, t)
	if err != nil {
		return nil, nil, err
	}

	if preview.AlreadyInstalled {
		if preview.ExistingVersion != "" {
			t.Infof("✓ %s@%s is already installed", name, preview.ExistingVersion)
		} else if preview.ExistingPath != "" {
			t.Infof("Found %s on %s: %s", name, preview.ExistingSource, preview.ExistingPath)
		}
		return preview, mgr, nil
	}

	if versionToShow := preview.DisplayVersion(); versionToShow != "" {
		t.SetName(fmt.Sprintf("%s@%s", name, versionToShow))
	}

	return preview, mgr, nil
}

func (i *Installer) executePackageInstallation(ctx context.Context, name string, pkg types.Package, preview *InstallPreview, mgr manager.PackageManager, t *task.Task, result *types.InstallResult) error {
	resolution := preview.Resolution
	actualVersion := preview.DisplayVersion()
	if resolution == nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return fmt.Errorf("failed to resolve package %s: empty resolution", name)
	}
	identity, err := i.resolveInstallIdentity(name, actualVersion, resolution)
	if err != nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return err
	}
	name = identity.Name
	taskName := name
	if actualVersion != "" {
		taskName = fmt.Sprintf("%s@%s", name, actualVersion)
	}
	t.SetName(taskName)
	if len(i.options.AssetFilters) > 0 && resolution.IsArchive {
		resolution.BinaryPath = name
	}

	if result != nil {
		result.Version = types.Version{Version: actualVersion}
		result.DownloadURL = resolution.DownloadURL
		result.ChecksumURL = resolution.ChecksumURL
		if resolution.Size > 0 {
			result.DownloadSize = resolution.Size
		}
	}

	if resolution.DownloadURL == "" {
		if resolution.Package.SignatureKey != "" && !i.options.SkipChecksum {
			if result != nil {
				result.Status = types.InstallStatusFailed
			}
			return fmt.Errorf("package %s sets signature_key, which the %s manager cannot check", name, mgr.Name())
		}
		t.Infof("Installing %s@%s using %s", name, actualVersion, mgr.Name())

		installOpts := types.InstallOptions{
			BinDir: i.options.BinDir,
			Force:  i.options.Force,
		}

		if err := mgr.Install(ctx, resolution, installOpts); err != nil {
			if result != nil {
				result.Status = types.InstallStatusFailed
			}
			return fmt.Errorf("installation failed: %w", err)
		}

		finalPath := filepath.Join(i.options.BinDir, name)
		if err := i.verifyInstalledArtifact(pkg, finalPath, resolution); err != nil {
			if result != nil {
				result.Status = types.InstallStatusFailed
			}
			return err
		}
		if err := i.finalizeInstallation(actualVersion, finalPath, pkg, t); err != nil {
			if result != nil {
				result.Status = types.InstallStatusFailed
			}
			return err
		}

		if result != nil {
			result.BinDir = i.options.BinDir
			if i.options.Force {
				result.Status = types.InstallStatusForcedInstalled
			} else {
				result.Status = types.InstallStatusInstalled
			}
		}
		return nil
	}

	// Refuse before the download rather than after it. Whether an artifact is an
	// operating-system package is known from its URL, and a system install needs
	// a confirmation a non-interactive caller cannot give — spending a large
	// download first only to discover nobody can answer wastes time and
	// bandwidth, and buries the reason under the download's own output.
	if extract.IsSystemInstallerExtension(extract.GetExtension(resolution.DownloadURL)) {
		if err := i.checkCanInstallSystemWide(name); err != nil {
			if result != nil {
				result.Status = types.InstallStatusFailed
			}
			return err
		}
	}

	downloadPath, err := i.downloadPackage(ctx, name, actualVersion, resolution, t)
	if err != nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return err
	}

	var finalPath string
	if extract.IsSystemInstaller(downloadPath) {
		finalPath, err = i.handleSystemInstaller(downloadPath, name, t)
	} else if resolution.IsArchive {
		if preparer, ok := mgr.(manager.ArchivePreparer); ok {
			finalPath, err = i.installPreparedArchive(ctx, preparer, downloadPath, resolution, t)
		} else {
			finalPath, err = i.handleArchiveInstallation(downloadPath, name, actualVersion, resolution, pkg, t)
		}
	} else if resolution.Package.Mode == "directory" {
		finalPath = filepath.Dir(downloadPath)
	} else {
		finalPath, err = i.handleDirectBinaryInstallation(downloadPath, name)
	}
	if err != nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return err
	}

	if resolution.Package.Mode == "directory" && result != nil {
		result.AppDir = filepath.Join(i.options.AppDir, resolution.Package.FolderName(actualVersion))
	}

	if err := i.verifyInstalledArtifact(pkg, finalPath, resolution); err != nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return err
	}

	if err := i.finalizeInstallation(actualVersion, finalPath, pkg, t); err != nil {
		if result != nil {
			result.Status = types.InstallStatusFailed
		}
		return err
	}

	if result != nil {
		result.BinDir = i.options.BinDir
		if i.options.Force {
			result.Status = types.InstallStatusForcedInstalled
		} else {
			result.Status = types.InstallStatusInstalled
		}
	}

	return nil
}

// moveExtractedDirectory moves an extracted archive directory to the target location
// It finds the first directory in workDir and moves it to targetDir, renaming as needed
func (i *Installer) moveExtractedDirectory(workDir, targetDir string, t *task.Task) error {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return fmt.Errorf("failed to read extracted directory: %w", err)
	}

	// Filter out hidden files (starting with '.')
	var visibleEntries []os.DirEntry
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".") {
			visibleEntries = append(visibleEntries, entry)
		}
	}

	if len(visibleEntries) == 0 {
		return fmt.Errorf("no visible files or directories found in extracted archive")
	}

	if len(visibleEntries) == 1 && visibleEntries[0].IsDir() {
		// Single directory: move it (existing behavior for compatibility)
		extractedDir := filepath.Join(workDir, visibleEntries[0].Name())
		return i.moveSingleDirectory(extractedDir, targetDir, t)
	} else {
		// Multiple items: move all contents to target directory
		return i.moveAllContents(workDir, targetDir, visibleEntries, t)
	}
}

// moveSingleDirectory moves a single extracted directory to the target location (existing behavior)
func (i *Installer) moveSingleDirectory(extractedDir, targetDir string, t *task.Task) error {
	// Remove target if it exists (for updates)
	if _, err := os.Stat(targetDir); err == nil {
		t.V(2).Infof("Removing existing directory: %s", targetDir)
		if err := os.RemoveAll(targetDir); err != nil {
			return fmt.Errorf("failed to remove existing directory: %w", err)
		}
	}

	// Ensure parent directory exists
	parentDir := filepath.Dir(targetDir)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("failed to create parent directory: %w", err)
	}

	// Move extracted directory to final location (falls back to copy across filesystems)
	if err := utils.Move(extractedDir, targetDir); err != nil {
		return fmt.Errorf("failed to move directory: %w", err)
	}

	return nil
}

// moveAllContents moves the entire extraction directory to become the target directory
func (i *Installer) moveAllContents(workDir, targetDir string, entries []os.DirEntry, t *task.Task) error {
	t.V(3).Infof("Moving entire directory (%d items) from %s to %s", len(entries), workDir, targetDir)

	// Remove target if it exists (for updates)
	if _, err := os.Stat(targetDir); err == nil {
		t.V(3).Infof("Removing existing directory: %s", targetDir)
		if err := os.RemoveAll(targetDir); err != nil {
			return fmt.Errorf("failed to remove existing directory: %w", err)
		}
	}

	// Ensure parent directory exists
	parentDir := filepath.Dir(targetDir)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("failed to create parent directory: %w", err)
	}

	// Move entire directory (falls back to copy across filesystems)
	if err := utils.Move(workDir, targetDir); err != nil {
		return fmt.Errorf("failed to move directory %s to %s: %w", workDir, targetDir, err)
	}

	t.V(3).Infof("Successfully moved entire directory to %s", targetDir)
	return nil
}

// downloadPackage handles package download using an already-resolved resolution
func (i *Installer) downloadPackage(ctx context.Context, name, resolvedVersion string, resolution *types.Resolution, t *task.Task) (string, error) {
	plat := resolution.Platform
	pkg := resolution.Package
	assetName := ""
	if resolution.GitHubAsset != nil {
		assetName = resolution.GitHubAsset.AssetName
	}

	if assetName != "" {
		t.Infof("Downloading %s for %s@%s (%s/%s) from %s", assetName, name, resolvedVersion, plat.OS, plat.Arch, resolution.DownloadURL)
	} else {
		t.Infof("Downloading %s@%s (%s/%s) from %s", name, resolvedVersion, plat.OS, plat.Arch, resolution.DownloadURL)
	}

	// Create bin directory if it doesn't exist
	if err := os.MkdirAll(i.options.BinDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create bin directory: %w", err)
	}

	var downloadPath string

	// Get file extension to determine download strategy
	ext := extract.GetExtension(resolution.DownloadURL)
	isSystemInstaller := extract.IsSystemInstallerExtension(ext)

	if resolution.IsArchive || isSystemInstaller {
		// Download to temp file with extension preserved (for archives and installers)
		downloadPath = filepath.Join(i.options.TmpDir, fmt.Sprintf("deps-%s-%s%s", name, resolvedVersion, ext))

		// Download with checksum verification if available
		if err := i.downloadVerified(resolution.DownloadURL, downloadPath, resolution.ChecksumURL, resolution, t); err != nil {
			return "", err
		}
	} else if pkg.WrapperScript != "" {
		// File with wrapper script - download to app directory
		appPath := filepath.Join(i.options.AppDir, pkg.FolderName(resolvedVersion))
		if err := os.MkdirAll(appPath, 0755); err != nil {
			return "", fmt.Errorf("failed to create app directory: %w", err)
		}

		// Extract filename from URL and download to app-dir
		filename := assetName
		if filename == "" {
			filename = filepath.Base(resolution.DownloadURL)
		}
		downloadPath = filepath.Join(appPath, filename)
		t.SetDescription("Downloading " + filename)

		if err := i.downloadVerified(resolution.DownloadURL, downloadPath, resolution.ChecksumURL, resolution, t); err != nil {
			return "", fmt.Errorf("failed to download %s: %w", name, err)
		}
	} else if pkg.Mode == "directory" {
		// A bare binary in directory mode is its app directory's only file, so the
		// same symlinks expose it as they expose the binary of an archive release.
		if err := i.checkExtraFilesBeforeReplacement(pkg, resolvedVersion); err != nil {
			return "", err
		}
		appPath := filepath.Join(i.options.AppDir, pkg.FolderName(resolvedVersion))
		if err := os.RemoveAll(appPath); err != nil {
			return "", fmt.Errorf("failed to remove existing app directory %s: %w", appPath, err)
		}
		if err := os.MkdirAll(appPath, 0755); err != nil {
			return "", fmt.Errorf("failed to create app directory: %w", err)
		}
		downloadPath = filepath.Join(appPath, name)
		t.SetDescription("Downloading " + filepath.Base(resolution.DownloadURL))
		if err := i.downloadVerified(resolution.DownloadURL, downloadPath, resolution.ChecksumURL, resolution, t); err != nil {
			return "", fmt.Errorf("failed to download %s: %w", name, err)
		}
		if err := os.Chmod(downloadPath, 0755); err != nil {
			return "", fmt.Errorf("failed to make %s executable: %w", downloadPath, err)
		}
	} else {
		// Direct binary download - download directly to bin directory
		downloadPath = filepath.Join(i.options.BinDir, name)
		if assetName != "" {
			t.SetDescription("Downloading " + assetName)
		} else {
			t.SetDescription("Downloading " + name)
		}

		if err := i.downloadVerified(resolution.DownloadURL, downloadPath, resolution.ChecksumURL, resolution, t); err != nil {
			return "", fmt.Errorf("failed to download %s: %w", name, err)
		}
	}

	return downloadPath, nil
}

// executePostProcessing runs the post-processing pipeline if configured.
func (i *Installer) executePostProcessing(pkg types.Package, workDir, targetPath string, t *task.Task) error {
	if len(pkg.PostProcess) == 0 {
		return nil
	}

	// Filter post-process commands by platform
	plat := i.getPlatform()
	filteredPostProcess := manager.FilterEntriesByPlatform(pkg.PostProcess, plat)

	if len(filteredPostProcess) == 0 {
		return nil
	}

	t.V(3).Infof("Applying post-process pipeline: %v", filteredPostProcess)

	// Create CEL pipeline from filtered expressions
	celPipeline := pipeline.NewCELPipeline(filteredPostProcess)
	if celPipeline == nil {
		return fmt.Errorf("failed to create CEL pipeline from expressions: %v", filteredPostProcess)
	}

	// Execute the CEL pipeline on the extracted contents
	evaluator := pipeline.NewCELPipelineEvaluator(workDir, targetPath, i.options.TmpDir, t, i.options.Debug)
	return evaluator.Execute(celPipeline)
}

// verifyInstalledArtifact rejects an install whose file the target platform cannot run.
// Without it a release asset that is really a checksum file or an error page installs
// silently, and only fails the next time the tool is invoked.
func (i *Installer) verifyInstalledArtifact(pkg types.Package, finalPath string, resolution *types.Resolution) error {
	if resolution != nil {
		pkg = resolution.Package
	}
	if len(pkg.PostProcess) > 0 || pkg.Mode == "directory" || pkg.WrapperScript != "" {
		return nil
	}

	assetName := filepath.Base(finalPath)
	if resolution != nil && resolution.GitHubAsset != nil && resolution.GitHubAsset.AssetName != "" {
		assetName = resolution.GitHubAsset.AssetName
	}

	err := VerifyExecutable(finalPath, assetName, i.getPlatform())
	if err == nil {
		return nil
	}

	return discardRejected(finalPath, fmt.Errorf("%s: %w", pkg.Name, err))
}

// discardRejected removes a file that failed verification and returns why it did.
// Left at the target path, a bad asset turns into a loop, where the next run cannot
// read its version and reinstalls, or is run by whoever accepts any installed version.
func discardRejected(path string, reason error) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%w (and %s could not be removed: %v)", reason, path, err)
	}
	return reason
}

// finalizeInstallation makes the binary executable and reports success.
func (i *Installer) finalizeInstallation(resolvedVersion, finalPath string, pkg types.Package, t *task.Task) error {
	// Make executable (skip for directories and when post-process was used)
	if len(pkg.PostProcess) == 0 && pkg.Mode != "directory" {
		fileInfo, err := os.Stat(finalPath)
		if err == nil && !fileInfo.IsDir() {
			if err := os.Chmod(finalPath, 0755); err != nil {
				return fmt.Errorf("failed to make binary executable: %w", err)
			}
		}
	}

	// Create symlinks for directory-mode packages
	if pkg.Mode == "directory" && len(pkg.Symlinks) > 0 {
		// Filter symlinks by platform
		plat := i.getPlatform()
		symlinkPatterns := manager.FilterEntriesByPlatform(pkg.Symlinks, plat)

		// Create symlinks if any patterns match
		if len(symlinkPatterns) > 0 {
			t.SetDescription("Creating symlinks")
			if err := i.createSymlinks(finalPath, i.options.BinDir, symlinkPatterns, t); err != nil {
				return fmt.Errorf("failed to create symlinks: %w", err)
			}
		}
	}

	// Create wrapper script if configured
	if pkg.WrapperScript != "" {
		t.SetDescription("Creating wrapper script")
		if err := i.createWrapperScript(pkg, resolvedVersion, i.options.BinDir, t); err != nil {
			return fmt.Errorf("failed to create wrapper script: %w", err)
		}
	}

	if err := i.verifyInstalledVersion(resolvedVersion, finalPath, pkg, t); err != nil {
		if pkg.Mode != "directory" && filepath.Dir(finalPath) == filepath.Clean(i.options.BinDir) {
			return discardRejected(finalPath, err)
		}
		return err
	}

	t.SetDescription(fmt.Sprintf("Installed to %s", finalPath))

	return nil
}

// verifyInstalledVersion rejects an install that reports another version than expected.
func (i *Installer) verifyInstalledVersion(resolvedVersion, finalPath string, pkg types.Package, t *task.Task) error {
	// Skip for: cross-platform installs (can't execute), version aliases (nothing concrete to compare)
	isCrossPlatform := (i.options.OSOverride != "" && i.options.OSOverride != runtime.GOOS) ||
		(i.options.ArchOverride != "" && i.options.ArchOverride != runtime.GOARCH)
	if pkg.VersionCommand != "" && !isCrossPlatform && !versionpkg.IsAlias(resolvedVersion) {
		t.SetDescription("Verifying installed version")

		// Resolve binary path and version command using the same logic as CheckExistingInstallation
		binPath := finalPath
		versionCmd := pkg.VersionCommand
		versionCheckMode := pkg.Mode

		// For directory-mode with symlinks, resolve through the symlink in bin-dir
		if pkg.Mode == "directory" && len(pkg.Symlinks) > 0 && !versionpkg.ContainsShellOperators(pkg.VersionCommand) {
			cmdParts := strings.Fields(pkg.VersionCommand)
			if len(cmdParts) > 0 && cmdParts[0] != "bash" && cmdParts[0] != "sh" {
				if target, err := filepath.EvalSymlinks(filepath.Join(i.options.BinDir, filepath.Base(cmdParts[0]))); err == nil {
					binPath = target
					versionCmd = strings.Join(cmdParts[1:], " ")
					versionCheckMode = ""
				}
			}
		}

		installedVersion, rawOutput, versionErr := versionpkg.GetInstalledVersionWithMode(t, binPath, versionCmd, pkg.VersionRegex, versionCheckMode)
		if versionErr != nil {
			if diagMsg := pipeline.DiagnoseLibraryIssues(binPath, t); diagMsg != "" {
				return fmt.Errorf("%s: version check failed: %w\n%s", pkg.Name, versionErr, diagMsg)
			}
			return fmt.Errorf("%s: version check failed: %w", pkg.Name, versionErr)
		}

		if pkg.VerifyExpr != "" {
			plat := i.getPlatform()
			ok, verifyErr := versionpkg.EvaluateVerifyExpr(pkg.VerifyExpr, installedVersion, resolvedVersion, rawOutput, plat.OS, plat.Arch)
			if verifyErr != nil {
				return fmt.Errorf("%s: verify_expr failed: %w", pkg.Name, verifyErr)
			}
			if !ok {
				return &VersionMismatchError{
					Tool:     pkg.Name,
					Expected: resolvedVersion,
					Got:      installedVersion,
				}
			}
		} else {
			status, _ := versionpkg.CompareVersions(installedVersion, resolvedVersion)
			if status != types.CheckStatusOK && status != types.CheckStatusNewer {
				return &VersionMismatchError{
					Tool:     pkg.Name,
					Expected: resolvedVersion,
					Got:      installedVersion,
				}
			}
		}
	}

	return nil
}

// handleArchiveInstallation processes an archive download (extraction, binary finding, post-processing).
func (i *Installer) handleArchiveInstallation(downloadPath, name, resolvedVersion string, resolution *types.Resolution, pkg types.Package, t *task.Task) (string, error) {
	// Auto-extract archive to working directory immediately after download
	workDir := filepath.Join(i.options.TmpDir, fmt.Sprintf("deps-extract-%s-%s", name, resolvedVersion))

	if _, extractErr := extract.Extract(downloadPath, workDir, t, extract.WithFullExtract()); extractErr != nil {
		return "", extractErr
	}

	// Set up cleanup
	cleanup := NewCleanupManager(i.options.Debug, i.shouldSkipCleanup(), t)
	cleanup.AddDirectory(workDir)
	cleanup.AddFile(downloadPath)
	defer cleanup.GetCleanupFunc()()

	// Use resolution.Package since managers can modify the mode
	resolvedPkg := resolution.Package

	var finalPath string

	// Handle directory mode installation
	if resolvedPkg.Mode == "directory" {
		t.SetDescription("Installing directory")

		if err := i.checkExtraFilesBeforeReplacement(resolvedPkg, resolvedVersion); err != nil {
			return "", err
		}
		// Move entire directory to app-dir/{package-name}/ (or app-dir/{name}{version}/ when versioned)
		targetDir := filepath.Join(i.options.AppDir, resolvedPkg.FolderName(resolvedVersion))
		if err := i.moveExtractedDirectory(workDir, targetDir, t); err != nil {
			return "", fmt.Errorf("failed to move directory: %w", err)
		}

		finalPath = targetDir

		// Run post-process operations inside the moved directory (sandboxed)
		if err := i.executePostProcessing(resolvedPkg, targetDir, targetDir, t); err != nil {
			return "", fmt.Errorf("failed to execute post-process pipeline: %w", err)
		}

	} else {
		finalPath = filepath.Join(i.options.BinDir, name)

		if err := i.executePostProcessing(resolvedPkg, workDir, finalPath, t); err != nil {
			return "", err
		}

		// Find and copy the binary from the extract dir to finalPath.
		{
			t.SetDescription("Searching for binary")
			binaryPath, err := extract.FindBinaryInDir(workDir, resolution.BinaryPath, t)
			if err != nil {
				return "", fmt.Errorf("failed to find binary %s: %w", name, err)
			}
			utils.LogFileFound(t, binaryPath, "binary")
			t.SetDescription("Installing binary")
			if err := utils.CopyFile(binaryPath, finalPath); err != nil {
				return "", fmt.Errorf("failed to install binary: %w", err)
			}
		}

		if fileInfo, err := os.Stat(finalPath); err == nil && !fileInfo.IsDir() {
			if err := os.Chmod(finalPath, 0755); err != nil {
				return "", fmt.Errorf("failed to make binary executable: %w", err)
			}
		}
	}

	return finalPath, nil
}

// checkCanInstallSystemWide reports whether a system installation can proceed.
//
// A system install mutates the machine outside bin-dir, so it is confirmed
// rather than assumed. Reading that confirmation needs a terminal: without one
// the prompt reads EOF and reports "cancelled by user", which is a confusing
// way to say nobody was there to ask.
func (i *Installer) checkCanInstallSystemWide(name string) error {
	if i.options.AssumeYes || system.CanPrompt() {
		return nil
	}
	return fmt.Errorf(
		"%s is an operating-system package and installs system-wide, which needs confirmation, "+
			"but stdin is not a terminal: re-run interactively or pass --yes", name)
}

// handleSystemInstaller handles system installer files (.pkg/.dmg/.msi/.deb)
func (i *Installer) handleSystemInstaller(installerPath, name string, t *task.Task) (string, error) {
	// Re-checked here because a cached artifact reaches this point without
	// passing through the download step's check.
	if err := i.checkCanInstallSystemWide(name); err != nil {
		return "", err
	}

	opts := &system.SystemInstallOptions{
		ToolName: name,
		Silent:   i.options.AssumeYes,
		Task:     t,
	}

	result, err := system.InstallSystemPackage(installerPath, "", opts)
	if err != nil {
		return "", fmt.Errorf("failed to install system package %s: %w", name, err)
	}

	// If we found the binary path, return it
	if result.BinaryPath != "" {
		return result.BinaryPath, nil
	}

	// If installation succeeded but we couldn't find the binary,
	// create a marker file in bin dir to indicate successful installation
	markerPath := filepath.Join(i.options.BinDir, name+".installed")
	if err := os.MkdirAll(i.options.BinDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create bin directory: %w", err)
	}

	installerInfo := fmt.Sprintf("System installer: %s\nInstall path: %s", installerPath, result.InstallPath)
	if err := os.WriteFile(markerPath, []byte(installerInfo), 0644); err != nil {
		return "", fmt.Errorf("failed to create installation marker: %w", err)
	}

	t.Infof("✓ System installation completed. Binary may be available in PATH as '%s'", name)
	return markerPath, nil
}

// handleDirectBinaryInstallation handles direct binary downloads (no extraction needed)
func (i *Installer) handleDirectBinaryInstallation(downloadPath, name string) (string, error) {
	// If download path is in app-dir (for wrapper scripts), return that path
	// Otherwise return bin-dir path
	if strings.HasPrefix(downloadPath, i.options.AppDir) {
		return downloadPath, nil
	}

	// For direct binary downloads to bin-dir, the path is already correct
	finalPath := filepath.Join(i.options.BinDir, name)
	return finalPath, nil
}

// createSymlinks creates symlinks from app directory to bin directory based on glob patterns
// Supports two formats:
// 1. Pattern only: "bin/tool" creates symlink with basename "tool"
// 2. Name->Pattern: "custom-name->bin/tool" creates symlink with name "custom-name"
func (i *Installer) createSymlinks(appPath, binDir string, patterns []string, t *task.Task) error {
	if len(patterns) == 0 {
		return nil
	}

	t.V(3).Infof("Creating symlinks from %s to %s", appPath, binDir)

	// Ensure bin directory exists
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create bin directory: %w", err)
	}

	for _, pattern := range patterns {
		// Parse symlink name mapping (e.g., "as.sh->arthas" or just "bin/tool")
		var linkName, targetPattern string
		if strings.Contains(pattern, "->") {
			parts := strings.SplitN(pattern, "->", 2)
			linkName = strings.TrimSpace(parts[0])
			targetPattern = strings.TrimSpace(parts[1])
		} else {
			targetPattern = pattern
		}

		// Resolve pattern relative to app directory
		fullPattern := filepath.Join(appPath, targetPattern)
		t.V(3).Infof("Resolving symlink pattern: %s", fullPattern)

		matches, err := filepath.Glob(fullPattern)
		if err != nil {
			return fmt.Errorf("failed to glob pattern %s: %w", targetPattern, err)
		}

		if len(matches) == 0 {
			t.Warnf("No files matched symlink pattern: %s", targetPattern)
			continue
		}

		for _, match := range matches {
			// Skip directories
			info, err := os.Stat(match)
			if err != nil {
				t.Warnf("Failed to stat %s: %v", match, err)
				continue
			}
			if info.IsDir() {
				continue
			}

			// Determine symlink name
			var symlinkName string
			if linkName != "" {
				// Use custom name from mapping
				symlinkName = linkName
			} else {
				// Use basename of matched file
				symlinkName = filepath.Base(match)
			}
			linkPath := filepath.Join(binDir, symlinkName)

			// Remove existing symlink or file if it exists
			if _, err := os.Lstat(linkPath); err == nil {
				if err := os.Remove(linkPath); err != nil {
					t.Warnf("Failed to remove existing symlink %s: %v", linkPath, err)
					continue
				}
			}

			// Ensure match is absolute
			absMatch := match
			if !filepath.IsAbs(match) {
				var err error
				absMatch, err = filepath.Abs(match)
				if err != nil {
					t.Warnf("Failed to get absolute path for %s: %v", match, err)
					continue
				}
			}

			// Ensure binDir is absolute
			absBinDir := binDir
			if !filepath.IsAbs(binDir) {
				var err error
				absBinDir, err = filepath.Abs(binDir)
				if err != nil {
					t.Warnf("Failed to get absolute path for bin directory %s: %v", binDir, err)
					continue
				}
			}

			// Calculate relative path from bin directory to target
			relTarget, err := filepath.Rel(absBinDir, absMatch)
			if err != nil {
				t.Warnf("Failed to calculate relative path from %s to %s: %v", absBinDir, absMatch, err)
				continue
			}

			// Create symlink with relative path
			if err := os.Symlink(relTarget, linkPath); err != nil {
				t.Warnf("Failed to create symlink %s -> %s: %v", linkPath, relTarget, err)
				continue
			}

			t.V(3).Infof("Created symlink: %s -> %s", linkPath, relTarget)
		}
	}

	return nil
}

// createWrapperScript creates a wrapper script in the bin directory based on the template
func (i *Installer) createWrapperScript(pkg types.Package, resolvedVersion, binDir string, t *task.Task) error {
	if pkg.WrapperScript == "" {
		return nil // No wrapper script configured
	}

	t.V(3).Infof("Creating wrapper script for %s", pkg.Name)

	plat := i.getPlatform()

	// Template the wrapper script content
	data := map[string]any{
		"appDir":     i.options.AppDir,
		"binDir":     binDir,
		"name":       pkg.Name,
		"folderName": pkg.FolderName(resolvedVersion),
		"version":    resolvedVersion,
		"os":         plat.OS,
		"arch":       plat.Arch,
	}

	scriptContent, err := gomplate.RunTemplate(data, gomplate.Template{Template: pkg.WrapperScript})
	if err != nil {
		return fmt.Errorf("failed to template wrapper script: %w", err)
	}

	// Ensure bin directory exists
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create bin directory: %w", err)
	}

	// Determine script name (use package name)
	scriptName := pkg.Name
	scriptPath := filepath.Join(binDir, scriptName)

	// Remove existing script if it exists
	if _, err := os.Lstat(scriptPath); err == nil {
		if err := os.Remove(scriptPath); err != nil {
			return fmt.Errorf("failed to remove existing wrapper script %s: %w", scriptPath, err)
		}
	}

	// Write the wrapper script
	if err := os.WriteFile(scriptPath, []byte(scriptContent), 0755); err != nil {
		return fmt.Errorf("failed to write wrapper script %s: %w", scriptPath, err)
	}

	t.V(3).Infof("Created wrapper script: %s", scriptPath)

	return nil
}

// resolveVersionConstraint resolves a version constraint to a specific version
func (i *Installer) resolveVersionConstraint(ctx context.Context, mgr manager.PackageManager, pkg types.Package, constraint string, t *task.Task) (string, error) {
	// Fast path for GitHub release manager:
	// - "latest": Resolve() will use REST API in a single call
	// - "stable": Resolve() will use REST API, filtering prereleases
	// - exact versions: Resolve() will try direct tag lookup first, then fall back
	// This avoids version_expr normalization for exact tags like "jdk-21.0.5+11"
	if mgr.Name() == "github_release" {
		if constraint == "latest" || constraint == "stable" || versionpkg.LooksLikeExactVersion(constraint) || versionpkg.IsCommitSHA(constraint) {
			t.V(3).Infof("Using fast path for '%s' constraint with github_release manager", constraint)
			return constraint, nil
		}
	}

	// Check if manager provides custom version resolution
	type customResolver interface {
		ResolveVersionConstraint(context.Context, types.Package, string, platform.Platform) (string, error)
	}

	if customMgr, ok := mgr.(customResolver); ok {
		t.V(3).Infof("Using custom version resolver for %s", mgr.Name())
		return customMgr.ResolveVersionConstraint(ctx, pkg, constraint, i.getPlatform())
	}

	// Use the centralized version resolver
	resolver := versionpkg.NewResolver(mgr)
	resolved, err := resolver.ResolveConstraint(ctx, pkg, constraint, i.getPlatform())
	return resolved.ResolvedString(), err
}

// downloadVerified downloads url to dest and checks it against its checksum and,
// for a package with a signature_key, its publisher's signature.
// --skip-checksum turns both off.
func (i *Installer) downloadVerified(url, dest, checksumURL string, resolution *types.Resolution, t *task.Task) error {
	if resolution.Package.SignatureKey == "" || i.options.SkipChecksum {
		return i.downloadWithChecksum(url, dest, checksumURL, resolution, t)
	}
	return i.downloadSigned(url, dest, checksumURL, resolution, t)
}

// downloadWithChecksum attempts to download with checksum verification
// using the provided checksum URL first, then falling back to URL pattern detection
func (i *Installer) downloadWithChecksum(url, dest, checksumURL string, resolution *types.Resolution, t *task.Task) error {
	displayName := ""
	if resolution.GitHubAsset != nil {
		displayName = resolution.GitHubAsset.AssetName
	}
	displayOption := download.WithDisplayName(displayName)
	// Skip checksum verification if requested
	if i.options.SkipChecksum {
		t.Debugf("Skipping checksum verification (--skip-checksum)")
		return download.Download(url, dest, t, displayOption, download.WithCacheDir(i.options.CacheDir), download.WithTimeout(i.options.Timeout))
	}

	// Priority 1: Use checksum from resolution if available (e.g., from GitHub GraphQL digest)
	if resolution.Checksum != "" {
		t.V(3).Infof("Using checksum from resolution: %s", resolution.Checksum)
		return download.Download(url, dest, t, displayOption, download.WithChecksum(resolution.Checksum), download.WithCacheDir(i.options.CacheDir), download.WithTimeout(i.options.Timeout))
	}

	// Priority 2: Try the provided checksum URL if configured
	if checksumURL != "" {
		t.V(3).Infof("Using configured checksum URL: %s", checksumURL)

		// Split comma-separated checksum URLs
		checksumURLs := strings.Split(checksumURL, ",")
		for i, url := range checksumURLs {
			checksumURLs[i] = strings.TrimSpace(url)
		}

		// Get checksum expression from package configuration
		checksumExpr := resolution.Package.ChecksumExpr

		var err error
		if len(checksumURLs) > 1 || checksumExpr != "" {
			// Parse the logical names from checksum file configuration
			// The checksumURL contains the original config like "checksums,checksums_hashes_order"
			checksumNames := strings.Split(resolution.Package.ChecksumFile, ",")
			for i, name := range checksumNames {
				checksumNames[i] = strings.TrimSpace(name)
			}

			// Use multi-file checksum with CEL support
			err = download.Download(url, dest, t, displayOption, download.WithChecksumURLsAndNames(checksumURLs, checksumNames, checksumExpr), download.WithPlatform(resolution.Platform.OS, resolution.Platform.Arch), download.WithCacheDir(i.options.CacheDir), download.WithTimeout(i.options.Timeout))
		} else {
			// Use single checksum file
			err = download.Download(url, dest, t, displayOption, download.WithChecksumURL(checksumURL), download.WithCacheDir(i.options.CacheDir), download.WithTimeout(i.options.Timeout))
		}

		if err == nil {
			return nil
		}

		// Handle checksum verification failure based on strict mode
		if i.options.StrictChecksum {
			// Strict mode: fail the installation when checksum verification fails
			return fmt.Errorf("checksum verification failed for %s: %w", filepath.Base(url), err)
		} else {
			// Non-strict mode: log warning and continue without verification
			t.Infof("⚠️ Checksum verification failed for %s: %v", filepath.Base(url), err)
		}
	}

	// Download without checksum verification (only reached in non-strict mode or when no checksum is configured)
	return download.Download(url, dest, t, displayOption, download.WithCacheDir(i.options.CacheDir), download.WithTimeout(i.options.Timeout))
}

// archMatches returns true if nativeArch (e.g. "x86_64", "arm64") corresponds
// to goArch (e.g. "amd64", "arm64").
func archMatches(nativeArch, goArch string) bool {
	if nativeArch == goArch {
		return true
	}
	return (nativeArch == "x86_64" && goArch == "amd64") ||
		(nativeArch == "amd64" && goArch == "x86_64")
}

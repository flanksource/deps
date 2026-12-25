package projectenv

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/flanksource/deps/pkg/installer"
	"github.com/flanksource/deps/pkg/manager/npm"
	"github.com/flanksource/deps/pkg/types"
)

type Options struct {
	Directory string
	Config    *types.DepsConfig
	Installer installer.InstallOptions
	Output    io.Writer
	// Only limits setup to these ecosystems: node, go, java or python. Empty sets up all the project uses.
	Only []string
}

type Result struct {
	ProjectDir  string      `json:"project_dir"`
	Tools       []Tool      `json:"tools"`
	Environment Environment `json:"environment"`
}

type Tool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	home    string
}

type Environment struct {
	Set         map[string]string `json:"set"`
	Unset       []string          `json:"unset"`
	PathPrepend []string          `json:"path_prepend"`
}

// Apply returns a child process environment with the project changes applied.
func (e Environment) Apply(base []string) []string {
	path := e.Path(base)
	env := make([]string, 0, len(base)+len(e.Set)+1)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := e.Set[key]; replaced || key == "PATH" || slices.Contains(e.Unset, key) {
			continue
		}
		env = append(env, entry)
	}
	for key, value := range e.Set {
		env = append(env, key+"="+value)
	}
	return append(env, "PATH="+path)
}

// Path applies the ordered prefix to the caller's search path.
func (e Environment) Path(base []string) string {
	var previous []string
	for _, entry := range base {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			previous = filepath.SplitList(value)
		}
	}
	paths := slices.Clone(e.PathPrepend)
	for _, path := range previous {
		if !slices.Contains(e.PathPrepend, path) {
			paths = append(paths, path)
		}
	}
	return strings.Join(paths, string(os.PathListSeparator))
}

type setup struct {
	Options
	only    ecosystems
	project project
	result  Result
	// nodeEngine reads a published npm package version's engines.node.
	nodeEngine func(ctx context.Context, name, version string) (string, error)
}

func Use(ctx context.Context, opts Options) (Result, error) {
	project, err := discover(opts.Directory)
	if err != nil {
		return Result{}, err
	}
	s, err := projectSetupFor(opts, project)
	if err != nil {
		return Result{}, err
	}
	if s.only, err = parseEcosystems(opts.Only); err != nil {
		return Result{}, err
	}
	return s.withProjectLock(ctx, s.installWorkspace)
}

func projectSetupFor(opts Options, project project) (*setup, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, fmt.Errorf("project toolchains support macOS and Linux")
	}
	if (opts.Installer.OSOverride != "" && opts.Installer.OSOverride != runtime.GOOS) ||
		(opts.Installer.ArchOverride != "" && opts.Installer.ArchOverride != runtime.GOARCH) {
		return nil, fmt.Errorf("project toolchains require the host platform (%s-%s)", runtime.GOOS, runtime.GOARCH)
	}
	if opts.Installer.AppDir == "" {
		return nil, fmt.Errorf("project toolchains require an app directory")
	}
	var err error
	if opts.Installer.AppDir, err = filepath.Abs(opts.Installer.AppDir); err != nil {
		return nil, err
	}
	s := &setup{Options: opts, project: project, nodeEngine: npm.New().NodeEngine, result: Result{
		ProjectDir: project.root,
		Tools:      []Tool{},
		Environment: Environment{
			Set: make(map[string]string), Unset: []string{}, PathPrepend: []string{},
		},
	}}
	if s.Output == nil {
		s.Output = io.Discard
	}
	return s, nil
}

func (s *setup) withProjectLock(ctx context.Context, install func(context.Context) error) (Result, error) {
	lock, err := lockProject(ctx, s.Installer.AppDir, s.project.root)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = lock.Close() }()
	if err := install(ctx); err != nil {
		return Result{}, err
	}
	return s.result, nil
}

func parseEcosystems(names []string) (ecosystems, error) {
	var only ecosystems
	for _, name := range names {
		switch name {
		case "node":
			only |= nodeEcosystem
		case "go":
			only |= goEcosystem
		case "java":
			only |= mavenEcosystem | gradleEcosystem
		case "python":
			only |= pythonEcosystem
		default:
			return 0, fmt.Errorf("unknown ecosystem %q, want node, go, java or python", name)
		}
	}
	return only, nil
}

func (s *setup) installWorkspace(ctx context.Context) error {
	projects, err := workspaceProjects(s.project)
	if err != nil {
		return err
	}
	for _, entry := range projects {
		s.project = entry.project
		previous := maps.Clone(s.result.Environment.Set)
		if err := s.installProject(ctx, entry.covered); err != nil {
			return err
		}
		for key, value := range previous {
			if s.result.Environment.Set[key] != value {
				return fmt.Errorf("project %s requires a different value for %s than its workspace", s.project.root, key)
			}
		}
	}
	versions := make(map[string]string)
	for _, tool := range s.result.Tools {
		if selfSwitching(tool.Name) {
			continue
		}
		if previous, found := versions[tool.Name]; found && previous != tool.Version {
			return fmt.Errorf("workspace requires incompatible %s versions %s and %s", tool.Name, previous, tool.Version)
		}
		versions[tool.Name] = tool.Version
	}
	return nil
}

func (s *setup) installProject(ctx context.Context, covered ecosystems) error {
	for _, step := range []struct {
		kind    ecosystems
		present bool
		install func(context.Context) error
	}{
		{nodeEcosystem, s.project.node != nil, s.installNode},
		{goEcosystem, s.project.goFile != nil || s.project.goWork != nil, s.installGo},
		{mavenEcosystem | gradleEcosystem, s.project.maven != nil || s.project.gradle, func(ctx context.Context) error {
			return s.installJava(ctx, covered&mavenEcosystem == 0 && s.project.maven != nil,
				covered&gradleEcosystem == 0 && s.project.gradle)
		}},
		{pythonEcosystem, s.project.python, s.installPython},
	} {
		if step.present && step.kind&covered != step.kind && (s.only == 0 || s.only&step.kind != 0) {
			if err := step.install(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// prependPath puts dir first on the search path, except that a directory a
// tool was found in outside the app directory (/usr/bin, /snap/bin) goes after
// every installed one: it can hold older copies of the tools deps installed.
func (s *setup) prependPath(dir string) {
	paths := s.result.Environment.PathPrepend
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == dir })
	at := 0
	if !s.installed(dir) {
		for at < len(paths) && s.installed(paths[at]) {
			at++
		}
	}
	s.result.Environment.PathPrepend = slices.Insert(paths, at, dir)
}

func (s *setup) installed(dir string) bool {
	rel, err := filepath.Rel(s.Installer.AppDir, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *setup) record(tool Tool) {
	if !slices.Contains(s.result.Tools, tool) {
		s.result.Tools = append(s.result.Tools, tool)
	}
}

func (s *setup) command(ctx context.Context, dir, binary string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = dir
	command.Env = s.result.Environment.Apply(os.Environ())
	return command
}

func (s *setup) run(ctx context.Context, dir, binary string, args ...string) error {
	if s.Installer.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Installer.Timeout)
		defer cancel()
	}
	command := s.command(ctx, dir, binary, args...)
	command.Stdout, command.Stderr = s.Output, s.Output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("%s in %s: %w", strings.Join(command.Args, " "), dir, err)
	}
	return nil
}

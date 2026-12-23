package projectenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	depsversion "github.com/flanksource/deps/pkg/version"
)

var partialNodeVersion = regexp.MustCompile(`^v?\d+(\.\d+)?$`)

type nodeSetup struct {
	requirements []string
	manager      string
	version      string
	locked       bool
}

// UseNode prepares the Node workspace containing the requested directory.
func UseNode(ctx context.Context, opts Options) (Result, error) {
	dir, err := filepath.Abs(opts.Directory)
	if err != nil {
		return Result{}, err
	}
	p, err := discover(dir)
	if err != nil {
		return Result{}, err
	}
	if p.node == nil || (p.root != dir && p.members[dir]&nodeEcosystem == 0) {
		p, err = readProject(dir)
		if err != nil {
			return Result{}, err
		}
	}
	if p.node == nil {
		return Result{}, fmt.Errorf("%s: missing package.json", opts.Directory)
	}
	s, err := projectSetupFor(opts, p)
	if err != nil {
		return Result{}, err
	}
	return s.withProjectLock(ctx, s.installNode)
}

// NodeTools provisions Node and a package manager without installing a project's dependencies.
func NodeTools(ctx context.Context, opts Options, manager string) (Result, error) {
	plan := nodeSetup{manager: manager}
	switch manager {
	case "pnpm":
		// Use a pnpm version that supports scoped registry auth from the CI environment.
		plan.requirements = []string{">=22.13.0"}
		plan.version = ">=11.22.0"
	case "npm":
	default:
		return Result{}, fmt.Errorf("unsupported Node package manager %q", manager)
	}
	s, err := projectSetupFor(opts, project{root: opts.Directory})
	if err != nil {
		return Result{}, err
	}
	_, err = s.installNodeTools(ctx, plan)
	return s.result, err
}

func (s *setup) installNode(ctx context.Context) error {
	plan, err := s.project.nodeSetup()
	if err != nil {
		return err
	}
	manager, err := s.installNodeTools(ctx, plan)
	if err != nil {
		return err
	}
	if err := s.run(ctx, s.project.root, manager.Path, nodeInstallArgs(plan.manager, plan.locked)...); err != nil {
		return err
	}
	for _, dir := range append([]string{s.project.root}, s.project.nodeMembers...) {
		bin := filepath.Join(dir, "node_modules", ".bin")
		found, err := exists(bin)
		if err != nil {
			return err
		}
		if found && !slices.Contains(s.result.Environment.PathPrepend, bin) {
			s.result.Environment.PathPrepend = append(s.result.Environment.PathPrepend, bin)
		}
	}
	return nil
}

func (s *setup) installNodeTools(ctx context.Context, plan nodeSetup) (Tool, error) {
	if plan.version == "" && len(plan.requirements) == 0 {
		plan.requirements = []string{"24.x || 26.x"}
	}
	// A lockfile identifies pnpm but doesn't pin its version. Resolve the
	// standalone binary first so its engine participates in Node selection.
	var manager Tool
	if plan.manager == "pnpm" && plan.version == "" {
		resolved, err := s.unpinnedPnpm(ctx, plan)
		if err != nil {
			return Tool{}, err
		}
		manager, plan.version = resolved, resolved.Version
	}
	engine, err := s.managerNodeEngine(ctx, plan)
	if err != nil {
		return Tool{}, err
	}
	runtime := intersectNodeRequirements(appendRequirement(plan.requirements, engine))
	node, err := s.tool(ctx, toolSpec{name: "node", registry: "node", constraint: runtime})
	if err != nil {
		return Tool{}, err
	}
	s.record(node)
	s.prependPath(filepath.Dir(node.Path))
	switch {
	case manager.Path == "":
		manager, err = s.nodeManager(ctx, node, plan)
	case !s.Installer.Force:
		// The selected Node may bring its own pnpm, which later commands would run.
		manager, err = s.tool(ctx, toolSpec{name: "pnpm", registry: "pnpm"})
	}
	if err != nil {
		return Tool{}, err
	}
	// pnpm runs the version each project's packageManager names
	// (manage-package-manager-versions), so the first pnpm on PATH serves every
	// member; one pinning another version still installs with its own binary.
	if !selfSwitching(manager.Name) || !slices.ContainsFunc(s.result.Tools, func(t Tool) bool { return t.Name == manager.Name }) {
		s.prependPath(filepath.Dir(manager.Path))
	}
	s.record(manager)
	return manager, nil
}

func (p project) nodeSetup() (nodeSetup, error) {
	plan := nodeSetup{}
	for _, dir := range append([]string{p.root}, p.nodeMembers...) {
		var manifest nodeManifest
		if err := readOptional(filepath.Join(dir, "package.json"), func(data []byte) error {
			return json.Unmarshal(data, &manifest)
		}); err != nil {
			return nodeSetup{}, err
		}
		pin, err := nodePin(dir)
		if err != nil {
			return nodeSetup{}, err
		}
		plan.requirements = appendRequirement(appendRequirement(plan.requirements, pin), manifest.Engines.Node)
		if err := plan.mergeManager(dir, manifest.PackageManager); err != nil {
			return nodeSetup{}, err
		}
	}
	if err := plan.selectLock(p.root); err != nil {
		return nodeSetup{}, err
	}
	return plan, nil
}

func appendRequirement(requirements []string, requirement string) []string {
	if requirement == "" || slices.Contains(requirements, requirement) {
		return requirements
	}
	return append(requirements, requirement)
}

// managerNodeEngine returns the Node.js requirement of the package manager
// version selected for the project, so a project that names only its package manager
// still gets a Node.js that manager runs on. Published versions are immutable,
// so the answer is cached under the app directory.
func (s *setup) managerNodeEngine(ctx context.Context, plan nodeSetup) (string, error) {
	if !depsversion.LooksLikeExactVersion(plan.version) {
		return "", nil
	}
	cache := filepath.Join(s.Installer.AppDir, ".node-engines", plan.manager+"@"+plan.version)
	if data, err := os.ReadFile(cache); err == nil {
		return string(data), nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	engine, err := s.nodeEngine(ctx, plan.manager, plan.version)
	if err != nil {
		return "", fmt.Errorf("%s@%s Node.js requirement: %w", plan.manager, plan.version, err)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		return "", err
	}
	return engine, os.WriteFile(cache, []byte(engine), 0o644)
}

func nodePin(dir string) (string, error) {
	var pin string
	for _, file := range []string{".nvmrc", ".node-version"} {
		if err := readOptional(filepath.Join(dir, file), func(data []byte) error {
			value, _, _ := strings.Cut(string(data), "#")
			value = strings.TrimSpace(value)
			if value == "" {
				return fmt.Errorf("missing Node version")
			}
			if pin != "" && strings.TrimPrefix(pin, "v") != strings.TrimPrefix(value, "v") {
				return fmt.Errorf("requested Node version %q conflicts with %q", value, pin)
			}
			pin = value
			return nil
		}); err != nil {
			return "", err
		}
	}
	return pin, nil
}

func intersectNodeRequirements(requirements []string) string {
	if len(requirements) == 1 {
		return requirements[0]
	}
	clauses := []string{""}
	for _, requirement := range requirements {
		var next []string
		for _, clause := range strings.Split(requirement, "||") {
			clause = strings.TrimSpace(clause)
			if partialNodeVersion.MatchString(clause) {
				clause = strings.TrimPrefix(clause, "v") + ".x"
			}
			for _, previous := range clauses {
				next = append(next, strings.TrimSpace(previous+" "+clause))
			}
		}
		clauses = next
	}
	return strings.Join(clauses, " || ")
}

func (p *nodeSetup) mergeManager(dir, value string) error {
	if value == "" {
		return nil
	}
	name, version, ok := strings.Cut(value, "@")
	if name != "npm" && name != "pnpm" {
		return fmt.Errorf("%s/package.json: unsupported package manager %q", dir, name)
	}
	if !ok || version == "" {
		return fmt.Errorf("%s/package.json: packageManager requires a version", dir)
	}
	version, _, _ = strings.Cut(version, "+sha")
	version = strings.TrimPrefix(version, "v")
	if !depsversion.LooksLikeExactVersion(version) {
		return fmt.Errorf("%s/package.json: invalid %s version %q", dir, name, version)
	}
	if p.manager != "" && (p.manager != name || p.version != version) {
		return fmt.Errorf("%s/package.json: %s conflicts with workspace package manager %s@%s", dir, value, p.manager, p.version)
	}
	p.manager, p.version = name, version
	return nil
}

func (p *nodeSetup) selectLock(root string) error {
	for _, lock := range []struct{ manager, file string }{
		{"npm", "package-lock.json"}, {"npm", "npm-shrinkwrap.json"}, {"pnpm", "pnpm-lock.yaml"},
		{"yarn", "yarn.lock"}, {"bun", "bun.lock"}, {"bun", "bun.lockb"},
	} {
		path := filepath.Join(root, lock.file)
		found, err := exists(path)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if lock.manager != "npm" && lock.manager != "pnpm" {
			return fmt.Errorf("%s: unsupported package manager %s", path, lock.manager)
		}
		if p.manager != "" && p.manager != lock.manager {
			return fmt.Errorf("%s conflicts with project package manager %s", path, p.manager)
		}
		p.manager, p.locked = lock.manager, true
	}
	if p.manager == "" {
		found, err := exists(filepath.Join(root, "pnpm-workspace.yaml"))
		if err != nil {
			return err
		}
		p.manager = "npm"
		if found {
			p.manager = "pnpm"
		}
	}
	return nil
}

// unpinnedPnpm resolves pnpm before Node is selected. A pnpm launcher on PATH
// can need Node to run, so an installed Node is tried before downloading pnpm.
func (s *setup) unpinnedPnpm(ctx context.Context, plan nodeSetup) (Tool, error) {
	spec := toolSpec{name: "pnpm", registry: "pnpm"}
	if s.Installer.Force {
		return s.tool(ctx, spec)
	}
	anyVersion, err := depsversion.ParseConstraint("")
	if err != nil {
		return Tool{}, err
	}
	if found, ok, err := s.findTool(ctx, spec, anyVersion); ok || err != nil {
		return found, err
	}
	runtime, err := depsversion.ParseConstraint(intersectNodeRequirements(plan.requirements))
	if err != nil {
		return Tool{}, fmt.Errorf("node version requirement: %w", err)
	}
	node, ok, err := s.findTool(ctx, toolSpec{name: "node", binary: "node", registry: "node"}, runtime)
	if err != nil {
		return Tool{}, err
	}
	if ok {
		path := slices.Clone(s.result.Environment.PathPrepend)
		defer func() { s.result.Environment.PathPrepend = path }()
		s.prependPath(filepath.Dir(node.Path))
	}
	return s.tool(ctx, spec)
}

func (s *setup) nodeManager(ctx context.Context, node Tool, plan nodeSetup) (Tool, error) {
	if plan.manager == "pnpm" {
		return s.tool(ctx, toolSpec{name: "pnpm", registry: "pnpm", constraint: plan.version})
	}
	spec := toolSpec{name: "npm", binary: "npm", registry: "npm", constraint: plan.version}
	bundled, err := s.probe(ctx, spec, filepath.Join(filepath.Dir(node.Path), "npm"))
	if err != nil {
		return Tool{}, err
	}
	if plan.version == "" || plan.version == bundled.Version {
		return bundled, nil
	}
	constraint, err := depsversion.ParseConstraint(plan.version)
	if err != nil {
		return Tool{}, err
	}
	if tool, ok, err := s.findTool(ctx, spec, constraint); ok || err != nil {
		return tool, err
	}
	return s.publishTool(ctx, spec, plan.version, constraint, func(stage string) error {
		return s.run(ctx, stage, bundled.Path, "install", "--global", "--prefix", stage, "--ignore-scripts", "--no-audit", "--no-fund", "npm@"+plan.version)
	})
}

// selfSwitching reports whether a tool picks its own version per project, so a
// workspace may pin it differently in different members.
func selfSwitching(name string) bool { return name == "pnpm" }

func nodeInstallArgs(manager string, locked bool) []string {
	if manager == "pnpm" {
		if locked {
			return []string{"install", "--frozen-lockfile", "--prod=false"}
		}
		return []string{"install", "--no-frozen-lockfile", "--prod=false"}
	}
	if locked {
		return []string{"ci", "--include=dev"}
	}
	return []string{"install", "--include=dev"}
}

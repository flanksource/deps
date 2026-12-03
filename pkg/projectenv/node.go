package projectenv

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	depsversion "github.com/flanksource/deps/pkg/version"
)

var partialNodeVersion = regexp.MustCompile(`^v?\d+(\.\d+)?$`)

type nodeSetup struct {
	runtime string
	manager string
	version string
	locked  bool
}

func (s *setup) installNode(ctx context.Context) error {
	plan, err := s.project.nodeSetup()
	if err != nil {
		return err
	}
	node, err := s.tool(ctx, toolSpec{name: "node", registry: "node", constraint: plan.runtime})
	if err != nil {
		return err
	}
	s.record(node)
	s.prependPath(filepath.Dir(node.Path))
	manager, err := s.nodeManager(ctx, node, plan)
	if err != nil {
		return err
	}
	s.prependPath(filepath.Dir(manager.Path))
	s.record(manager)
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

func (p project) nodeSetup() (nodeSetup, error) {
	plan := nodeSetup{}
	var requirements []string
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
		for _, requirement := range []string{pin, manifest.Engines.Node} {
			if requirement != "" && !slices.Contains(requirements, requirement) {
				requirements = append(requirements, requirement)
			}
		}
		if err := plan.mergeManager(dir, manifest.PackageManager); err != nil {
			return nodeSetup{}, err
		}
	}
	if err := plan.selectLock(p.root); err != nil {
		return nodeSetup{}, err
	}
	plan.runtime = intersectNodeRequirements(requirements)
	return plan, nil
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

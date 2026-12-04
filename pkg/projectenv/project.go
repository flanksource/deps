package projectenv

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/hairyhenderson/toml"
	"golang.org/x/mod/modfile"
	"gopkg.in/yaml.v3"
)

type project struct {
	root        string
	node        *nodeManifest
	goFile      *modfile.File
	goWork      *modfile.WorkFile
	maven       *mavenManifest
	gradle      bool
	settings    bool
	python      bool
	pyproject   *pythonManifest
	members     map[string]ecosystems
	nodeMembers []string
}

type ecosystems uint8

const (
	nodeEcosystem ecosystems = 1 << iota
	goEcosystem
	mavenEcosystem
	gradleEcosystem
	pythonEcosystem
)

type projectSetup struct {
	project project
	covered ecosystems
}

type nodeManifest struct {
	PackageManager string `json:"packageManager"`
	Engines        struct {
		Node string `json:"node"`
	} `json:"engines"`
	Workspaces json.RawMessage `json:"workspaces"`
}

type mavenManifest struct {
	Modules    []string `xml:"modules>module"`
	Properties struct {
		JavaVersion string `xml:"java.version"`
	} `xml:"properties"`
}

type pythonManifest struct {
	Project *struct {
		RequiresPython string `toml:"requires-python"`
	} `toml:"project"`
	Tool struct {
		UV *struct {
			Workspace struct {
				Members []string `toml:"members"`
				Exclude []string `toml:"exclude"`
			} `toml:"workspace"`
		} `toml:"uv"`
		Poetry map[string]any `toml:"poetry"`
	} `toml:"tool"`
}

func discover(dir string) (project, error) {
	start, err := filepath.Abs(dir)
	if err != nil {
		return project{}, err
	}
	info, err := os.Stat(start)
	if err != nil {
		return project{}, fmt.Errorf("open project directory: %w", err)
	}
	if !info.IsDir() {
		return project{}, fmt.Errorf("%s is not a directory", start)
	}
	var selected project
	for dir := start; ; dir = filepath.Dir(dir) {
		candidate, err := readProject(dir)
		if err != nil {
			return project{}, err
		}
		if candidate.detected() && (selected.root == "" || candidate.contains(selected)) {
			selected = candidate
		}
		boundary, err := exists(filepath.Join(dir, ".git"))
		if err != nil {
			return project{}, err
		}
		if boundary || filepath.Dir(dir) == dir {
			break
		}
	}
	if selected.root == "" {
		return project{}, fmt.Errorf("no supported project manifest found from %s", start)
	}
	return selected, nil
}

func (p project) detected() bool {
	return p.node != nil || p.goFile != nil || p.goWork != nil || p.maven != nil || p.gradle || p.python
}

func (p project) contains(child project) bool {
	return p.members[child.root] != 0
}

func readProject(root string) (project, error) {
	p := project{root: root, members: make(map[string]ecosystems)}
	for _, manifest := range []struct {
		name string
		load func([]byte) error
	}{
		{"package.json", func(data []byte) error { return json.Unmarshal(data, &p.node) }},
		{"go.mod", func(data []byte) error { var err error; p.goFile, err = modfile.Parse("go.mod", data, nil); return err }},
		{"go.work", func(data []byte) error {
			var err error
			p.goWork, err = modfile.ParseWork("go.work", data, nil)
			return err
		}},
		{"pom.xml", func(data []byte) error { return xml.Unmarshal(data, &p.maven) }},
		{"pyproject.toml", func(data []byte) error { p.pyproject = &pythonManifest{}; return toml.Unmarshal(data, p.pyproject) }},
	} {
		if err := readOptional(filepath.Join(root, manifest.name), manifest.load); err != nil {
			return project{}, err
		}
	}
	settings, err := hasAny(root, "settings.gradle", "settings.gradle.kts")
	if err != nil {
		return project{}, err
	}
	gradle, err := hasAny(root, "build.gradle", "build.gradle.kts", "gradlew")
	if err != nil {
		return project{}, err
	}
	p.settings, p.gradle = settings, settings || gradle
	p.python, err = hasAny(root, "requirements.txt", "uv.lock", "poetry.lock", "Pipfile", "Pipfile.lock")
	if err != nil {
		return project{}, err
	}
	if m := p.pyproject; m != nil {
		p.python = p.python || m.Project != nil || m.Tool.UV != nil || m.Tool.Poetry != nil
	}
	if err := p.readMembers(); err != nil {
		return project{}, err
	}
	return p, nil
}

func (p *project) readMembers() error {
	if p.node != nil {
		members, err := nodeWorkspaces(p.root, p.node.Workspaces)
		if err != nil {
			return err
		}
		p.nodeMembers = members
		p.addMembers(members, nodeEcosystem)
	}
	if p.goWork != nil {
		for _, use := range p.goWork.Use {
			p.members[projectPath(p.root, use.Path)] |= goEcosystem
		}
	}
	if p.maven != nil {
		for _, module := range p.maven.Modules {
			p.members[projectPath(p.root, module)] |= mavenEcosystem
		}
	}
	if p.pyproject != nil && p.pyproject.Tool.UV != nil {
		workspace := p.pyproject.Tool.UV.Workspace
		members, err := workspaceDirs(p.root, "pyproject.toml", workspace.Members, workspace.Exclude)
		if err != nil {
			return err
		}
		p.addMembers(members, pythonEcosystem)
	}
	if p.settings {
		members, err := gradleMembers(p.root)
		if err != nil {
			return err
		}
		p.addMembers(members, gradleEcosystem)
	}
	return nil
}

func (p project) addMembers(members []string, kind ecosystems) {
	for _, member := range members {
		p.members[member] |= kind
	}
}

func workspaceProjects(root project) ([]projectSetup, error) {
	var projects []projectSetup
	visited := make(map[string]bool)
	var visit func(project, string, ecosystems) error
	visit = func(p project, canonical string, covered ecosystems) error {
		visited[canonical] = true
		projects = append(projects, projectSetup{project: p, covered: covered})
		for _, member := range slices.Sorted(maps.Keys(p.members)) {
			canonical, err := filepath.EvalSymlinks(member)
			if err != nil {
				return fmt.Errorf("open workspace member %s: %w", member, err)
			}
			if visited[canonical] {
				continue
			}
			child, err := readProject(member)
			if err != nil {
				return err
			}
			if err := visit(child, canonical, p.members[member]); err != nil {
				return err
			}
		}
		return nil
	}
	canonical, err := filepath.EvalSymlinks(root.root)
	if err != nil {
		return nil, err
	}
	if err := visit(root, canonical, 0); err != nil {
		return nil, err
	}
	return projects, nil
}

func nodeWorkspaces(root string, raw json.RawMessage) ([]string, error) {
	var patterns []string
	if len(raw) > 0 && json.Unmarshal(raw, &patterns) != nil {
		var object struct {
			Packages []string `json:"packages"`
		}
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, fmt.Errorf("%s/package.json workspaces: %w", root, err)
		}
		patterns = object.Packages
	}
	var workspace struct {
		Packages []string `yaml:"packages"`
	}
	if err := readOptional(filepath.Join(root, "pnpm-workspace.yaml"), func(data []byte) error {
		return yaml.Unmarshal(data, &workspace)
	}); err != nil {
		return nil, err
	}
	patterns = append(patterns, workspace.Packages...)
	var include, exclude []string
	for _, pattern := range patterns {
		if stripped, excluded := strings.CutPrefix(pattern, "!"); excluded {
			exclude = append(exclude, stripped)
		} else {
			include = append(include, pattern)
		}
	}
	return workspaceDirs(root, "package.json", include, exclude)
}

func workspaceDirs(root, manifest string, include, exclude []string) ([]string, error) {
	var dirs []string
	root = filepath.Clean(root)
	for _, pattern := range include {
		// Glob from the pattern's static prefix, which may be outside root
		// ("../shared/*"): an fs.FS rooted at root cannot reach it.
		base, rest := doublestar.SplitPattern(filepath.ToSlash(filepath.Join(root, pattern, manifest)))
		found, err := exists(base)
		if err != nil {
			return nil, fmt.Errorf("discover %s workspace %q in %s: %w", manifest, pattern, root, err)
		}
		if !found {
			continue
		}
		matches, err := doublestar.Glob(os.DirFS(base), rest, doublestar.WithNoFollow(), doublestar.WithFailOnIOErrors())
		if err != nil {
			return nil, fmt.Errorf("discover %s workspace %q in %s: %w", manifest, pattern, root, err)
		}
		for _, match := range matches {
			dir := filepath.Join(base, filepath.Dir(match))
			parts := strings.Split(filepath.ToSlash(match), "/")
			if dir == root || slices.Contains(parts, "node_modules") || slices.Contains(parts, ".git") || slices.Contains(parts, ".venv") {
				continue
			}
			rel, err := filepath.Rel(root, dir)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(exclude, func(pattern string) bool {
				return doublestar.MatchUnvalidated(filepath.ToSlash(filepath.Clean(pattern)), filepath.ToSlash(rel))
			}) {
				continue
			}
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), nil
}

func projectPath(root, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(root, path)
}

func readOptional(path string, parse func([]byte) error) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := parse(data); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func hasAny(root string, names ...string) (bool, error) {
	for _, name := range names {
		if found, err := exists(filepath.Join(root, name)); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

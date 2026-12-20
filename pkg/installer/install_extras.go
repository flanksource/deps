package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/deps/pkg/types"
)

// ResolveInstallTools expands named package extras before starting installation tasks.
func (i *Installer) ResolveInstallTools(args []string) ([]ToolSpec, error) {
	tools, err := ParseTools(args)
	if err != nil {
		return nil, err
	}
	return i.resolveTools(tools)
}

func (i *Installer) resolveTools(tools []ToolSpec) ([]ToolSpec, error) {
	var extraNames []string
	requested := make(map[string]bool, len(tools))
	seen := make(map[ToolSpec]int, len(tools))
	resolved := make([]ToolSpec, 0, len(tools))
	for _, tool := range tools {
		name, extra, hasExtra := strings.Cut(tool.Name, "[")
		if hasExtra || strings.Contains(name, "]") {
			var closed bool
			extra, closed = strings.CutSuffix(extra, "]")
			if !closed || name == "" || extra == "" || strings.ContainsAny(name+extra, "[]") {
				return nil, fmt.Errorf("invalid package extra in %q: expected package[extra]", tool.Name)
			}
			tool.Name = name
		} else if i.depsConfig != nil && i.depsConfig.Registry[name].Extras["default"] != nil {
			extra = "default"
		}
		profile := ""
		if extra != "" {
			members, err := i.packageExtra(name, extra)
			if err != nil {
				return nil, err
			}
			extraNames = append(extraNames, members...)
			if len(i.depsConfig.Registry[name].ExtraFiles[extra]) > 0 {
				profile = extra
			}
		}
		requested[i.installPackageName(tool.Name)] = true
		idx, ok := seen[tool]
		if !ok {
			idx = len(resolved)
			seen[tool] = idx
			resolved = append(resolved, tool)
		}
		if profile != "" {
			if previous := resolved[idx].Profile; previous != "" && previous != profile {
				return nil, fmt.Errorf("conflicting extras %q and %q for %s", previous, profile, name)
			}
			resolved[idx].Profile = profile
		}
	}
	for _, name := range extraNames {
		if canonical := i.installPackageName(name); !requested[canonical] {
			resolved = append(resolved, ToolSpec{Name: name})
			requested[canonical] = true
		}
	}
	return resolved, nil
}

func (i *Installer) installPackageName(name string) string {
	if i.depsConfig != nil {
		if canonical := i.depsConfig.Registry[name].Name; canonical != "" {
			return canonical
		}
	}
	return name
}

func (i *Installer) packageExtra(name, extra string) ([]string, error) {
	_, pkg, err := i.lookupPackage(name)
	if err != nil {
		return nil, err
	}
	members, ok := pkg.Extras[extra]
	if !ok {
		return nil, fmt.Errorf("package %q does not declare extra %q", name, extra)
	}
	for _, member := range members {
		if _, ok := i.depsConfig.Registry[member]; !ok {
			return nil, fmt.Errorf("package %q extra %q refers to unknown package %q", name, extra, member)
		}
	}
	return members, nil
}

func (i *Installer) installExtraFiles(tool ToolSpec, pkg types.Package) (result error) {
	if tool.Profile == "" {
		return nil
	}
	files := pkg.ExtraFiles[tool.Profile]
	folder := pkg.FolderName(tool.Version)
	if pkg.Mode != "directory" || len(files) == 0 || !filepath.IsLocal(folder) || filepath.Base(folder) != folder || folder == "." {
		return fmt.Errorf("invalid file extra %s[%s]", tool.Name, tool.Profile)
	}
	root, err := os.OpenRoot(i.options.AppDir)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	for name, data := range files {
		if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
			return fmt.Errorf("invalid extra filename %q", name)
		}
		path := filepath.Join(folder, name)
		file, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if errors.Is(err, os.ErrExist) {
			existing, err := root.ReadFile(path)
			if err != nil {
				return err
			}
			if string(existing) != data {
				return fmt.Errorf("refusing to overwrite modified %s", path)
			}
			continue
		}
		if err != nil {
			return err
		}
		_, err = file.WriteString(data)
		if err = errors.Join(err, file.Close()); err != nil {
			return errors.Join(err, root.Remove(path))
		}
	}
	return nil
}

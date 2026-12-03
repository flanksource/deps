package installer

import (
	"fmt"
	"strings"
)

// ResolveInstallTools expands named package extras before starting installation tasks.
func (i *Installer) ResolveInstallTools(args []string) ([]ToolSpec, error) {
	tools, err := ParseTools(args)
	if err != nil {
		return nil, err
	}
	var extraNames []string
	requested := make(map[string]bool, len(tools))
	seen := make(map[ToolSpec]bool, len(tools))
	resolved := make([]ToolSpec, 0, len(tools))
	for _, tool := range tools {
		name, extra, hasExtra := strings.Cut(tool.Name, "[")
		if hasExtra || strings.Contains(name, "]") {
			extra, closed := strings.CutSuffix(extra, "]")
			if !closed || name == "" || extra == "" || strings.ContainsAny(name+extra, "[]") {
				return nil, fmt.Errorf("invalid package extra in %q: expected package[extra]", tool.Name)
			}
			members, err := i.packageExtra(name, extra)
			if err != nil {
				return nil, err
			}
			extraNames = append(extraNames, members...)
			tool.Name = name
		}
		requested[i.installPackageName(tool.Name)] = true
		if !seen[tool] {
			resolved = append(resolved, tool)
			seen[tool] = true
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

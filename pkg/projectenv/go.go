package projectenv

import (
	"context"
	"fmt"
	goversion "go/version"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/modfile"
)

var goVersionOutput = regexp.MustCompile(`(?m)^go version go(\d+\.\d+(?:\.\d+(?:-[\w.-]+)?)?)\s`)

func (s *setup) installGo(ctx context.Context) error {
	project := s.project
	minimum, members, err := project.goRequirements()
	if err != nil {
		return err
	}
	// auto lets an installed go satisfy the project by switching to the
	// toolchain its go.mod asks for, so deps installs Go only when that fails.
	s.result.Environment.Set["GOTOOLCHAIN"] = "auto"
	s.result.Environment.Unset = append(s.result.Environment.Unset, "GOROOT")
	goTool, err := s.tool(ctx, toolSpec{name: "go", registry: "go", constraint: minimum, pattern: goVersionOutput, args: []string{"version"}, dir: project.root})
	if err != nil {
		return err
	}
	s.record(goTool)
	s.prependPath(filepath.Dir(goTool.Path))
	if project.goWork != nil {
		s.result.Environment.Set["GOWORK"] = filepath.Join(project.root, "go.work")
	} else {
		s.result.Environment.Set["GOWORK"] = "off"
	}
	for _, dir := range members {
		if err := s.run(ctx, dir, goTool.Path, "mod", "download"); err != nil {
			return err
		}
	}
	return nil
}

func (p project) goRequirements() (string, []string, error) {
	var minimum string
	var members []string
	if p.goWork != nil {
		minimum = goMinimum(p.goWork.Go, p.goWork.Toolchain)
		for _, use := range p.goWork.Use {
			dir := projectPath(p.root, use.Path)
			path := filepath.Join(dir, "go.mod")
			data, err := os.ReadFile(path)
			if err != nil {
				return "", nil, fmt.Errorf("read Go workspace member: %w", err)
			}
			member, err := modfile.Parse(path, data, nil)
			if err != nil {
				return "", nil, err
			}
			if version := goMinimum(member.Go, nil); goversion.Compare(version, minimum) > 0 {
				minimum = version
			}
			members = append(members, dir)
		}
	} else if p.goFile != nil {
		minimum = goMinimum(p.goFile.Go, p.goFile.Toolchain)
		members = append(members, p.root)
	}
	if minimum == "" {
		return "", members, nil
	}
	return ">=" + strings.TrimPrefix(minimum, "go"), members, nil
}

func goMinimum(language *modfile.Go, preferred *modfile.Toolchain) string {
	var minimum string
	if language != nil {
		minimum = "go" + language.Version
	}
	if preferred != nil && goversion.Compare(preferred.Name, minimum) > 0 {
		minimum = preferred.Name
	}
	return minimum
}

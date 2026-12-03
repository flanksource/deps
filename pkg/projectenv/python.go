package projectenv

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
)

var (
	uvVersion     = regexp.MustCompile(`(?m)^uv (\d+\.\d+\.\d+)\b`)
	pythonVersion = regexp.MustCompile(`(?m)^Python (\d+\.\d+\.\d+(?:[a-z]+\d+)?)\s*$`)
)

func (s *setup) installPython(ctx context.Context) error {
	project := s.project
	unsupported, err := hasAny(project.root, "poetry.lock", "Pipfile", "Pipfile.lock")
	if err != nil {
		return err
	}
	if unsupported || (project.pyproject != nil && project.pyproject.Project == nil && project.pyproject.Tool.Poetry != nil) {
		return fmt.Errorf("%s: Poetry and Pipenv are unsupported; deps use accepts uv projects and requirements.txt", project.root)
	}
	uv, err := s.tool(ctx, toolSpec{name: "uv", registry: "uv", pattern: uvVersion})
	if err != nil {
		return err
	}
	s.record(uv)
	s.prependPath(filepath.Dir(uv.Path))
	venv := filepath.Join(project.root, ".venv")
	s.result.Environment.Unset = append(s.result.Environment.Unset, "PYTHONHOME")
	s.result.Environment.Set["UV_PROJECT_ENVIRONMENT"] = venv
	if err := s.syncPython(ctx, uv.Path, venv); err != nil {
		return err
	}
	python, err := s.probe(ctx, toolSpec{name: "python", pattern: pythonVersion}, filepath.Join(venv, "bin", "python"))
	if err != nil {
		return err
	}
	s.record(python)
	s.result.Environment.Set["VIRTUAL_ENV"] = venv
	s.prependPath(filepath.Dir(python.Path))
	return nil
}

func (s *setup) syncPython(ctx context.Context, uv, venv string) error {
	root := s.project.root
	locked, err := exists(filepath.Join(root, "uv.lock"))
	if err != nil {
		return err
	}
	manifest := s.project.pyproject
	if locked || (manifest != nil && (manifest.Project != nil || manifest.Tool.UV != nil)) {
		args := []string{"sync"}
		if locked {
			args = append(args, "--locked")
		}
		return s.run(ctx, root, uv, args...)
	}
	if err := s.run(ctx, root, uv, "venv", "--allow-existing", venv); err != nil {
		return err
	}
	return s.run(ctx, root, uv, "pip", "install", "--python", filepath.Join(venv, "bin", "python"), "-r", "requirements.txt")
}

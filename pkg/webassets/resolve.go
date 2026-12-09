package webassets

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

func resolvePackage(pkg Package, opts Options) (string, error) {
	if err := pkg.validate(); err != nil {
		return "", err
	}
	registry, err := registryURL(pkg.Registry)
	if err != nil {
		return "", err
	}
	ctx := opts.ctx()
	pnpm, environment, err := opts.packageManager(ctx, "pnpm")
	if err != nil {
		return "", err
	}
	env := environment.Apply(os.Environ())
	storePath, err := toolOutput(ctx, pnpm.Path, env, opts.Directory, "store", "path", "--config.manage-package-manager-versions=false")
	if err != nil {
		return "", err
	}
	store := strings.TrimSpace(string(storePath))
	if !filepath.IsAbs(store) {
		return "", fmt.Errorf("pnpm returned an invalid store path %q", store)
	}
	cache := filepath.Join(filepath.Dir(store), "deps-assets")
	key := sha256.Sum256([]byte(registry.String() + "\x00" + pkg.Name + "\x00" + pkg.Version + "\x00" + pkg.Integrity))
	target := filepath.Join(cache, fmt.Sprintf("%x", key))
	dir := packageDir(target, pkg.Name)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	env, err = registryEnv(env, registry, pkg.Registry != "", pkg.Name, "pnpm")
	if err != nil {
		return "", err
	}
	if err := installPackage(ctx, installRequest{
		pkg: pkg, target: target, pnpm: pnpm.Path, env: env, registry: registry.String(), store: filepath.Dir(store),
	}); err != nil {
		return "", fmt.Errorf("install %s@%s: %w", pkg.Name, pkg.Version, err)
	}
	return dir, nil
}

type installRequest struct {
	pkg             Package
	target, pnpm    string
	registry, store string
	env             []string
}

func installPackage(ctx context.Context, request installRequest) error {
	cache := filepath.Dir(request.target)
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(cache, ".install-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := writeInstallManifest(stage, request); err != nil {
		return err
	}
	args := []string{"install", "--prod", "--ignore-scripts", "--ignore-pnpmfile", "--store-dir=" + request.store}
	if _, err := toolOutput(ctx, request.pnpm, request.env, stage, append(args, "--lockfile-only", "--no-frozen-lockfile")...); err != nil {
		return err
	}
	if err := verifyLock(stage, request.pkg); err != nil {
		return err
	}
	if _, err := toolOutput(ctx, request.pnpm, request.env, stage, append(args, "--frozen-lockfile")...); err != nil {
		return err
	}
	if _, err := os.Stat(packageDir(stage, request.pkg.Name)); err != nil {
		return err
	}
	if err := os.Rename(stage, request.target); err != nil {
		// A concurrent install may have published the same verified cache entry.
		if _, statErr := os.Stat(packageDir(request.target, request.pkg.Name)); statErr != nil {
			return err
		}
	}
	return nil
}

func writeInstallManifest(dir string, request installRequest) error {
	pkg := request.pkg
	if err := writeJSON(filepath.Join(dir, "package.json"), map[string]any{
		"name": "deps-web-assets", "private": true, "dependencies": map[string]string{pkg.Name: pkg.Version},
	}); err != nil {
		return err
	}
	registries := map[string]string{"default": request.registry}
	if scope, _, ok := strings.Cut(pkg.Name, "/"); ok {
		registries[scope] = request.registry
	}
	config, err := yaml.Marshal(map[string]any{
		"minimumReleaseAgeExclude":     []string{pkg.Name + "@" + pkg.Version},
		"managePackageManagerVersions": false,
		"verifyStoreIntegrity":         true,
		"registries":                   registries,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pnpm-workspace.yaml"), config, 0o600)
}

func verifyLock(dir string, pkg Package) error {
	data, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml"))
	if err != nil {
		return err
	}
	var lock struct {
		Packages map[string]struct {
			Resolution struct {
				Integrity string `yaml:"integrity"`
			} `yaml:"resolution"`
		} `yaml:"packages"`
	}
	if err := yaml.Unmarshal(data, &lock); err != nil {
		return fmt.Errorf("read pnpm bundle lockfile: %w", err)
	}
	key := pkg.Name + "@" + pkg.Version
	if observed := lock.Packages[key].Resolution.Integrity; observed != pkg.Integrity {
		return fmt.Errorf("%s SHA-512 integrity mismatch: expected %q, got %q", key, pkg.Integrity, observed)
	}
	if len(lock.Packages) != 1 {
		return fmt.Errorf("%s web bundle must have no package dependencies", key)
	}
	return nil
}

func packageDir(dir, name string) string {
	return filepath.Join(dir, "node_modules", filepath.FromSlash(name))
}

func writeJSON(filename string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(filename, data, 0o600)
}

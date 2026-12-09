package webassets

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// PublishOptions describes the already-built tree to put under dist in the npm package.
type PublishOptions struct {
	Options
	Registry   string
	Repository string
}

// Publish uploads an immutable package and returns the pin required by Serve.
func Publish(name string, opts PublishOptions) (Package, error) {
	if err := validateName(name); err != nil {
		return Package{}, err
	}
	if opts.Registry == "" || opts.Directory == "" {
		return Package{}, fmt.Errorf("publishing assets requires a registry and build directory")
	}
	registry, err := registryURL(opts.Registry)
	if err != nil {
		return Package{}, err
	}
	project := opts.projectOptions()
	stage, err := os.MkdirTemp(project.Installer.TmpDir, "deps-assets-pack-")
	if err != nil {
		return Package{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	version, fileCount, err := stageBundle(os.DirFS(opts.Directory), stage, name, opts.Repository)
	if err != nil {
		return Package{}, err
	}
	ctx := opts.ctx()
	npm, environment, err := opts.packageManager(ctx, "npm")
	if err != nil {
		return Package{}, err
	}
	env, err := registryEnv(environment.Apply(os.Environ()), registry, true, name, "npm")
	if err != nil {
		return Package{}, err
	}
	pack, err := packBundle(ctx, npm.Path, env, stage, fileCount)
	if err != nil {
		return Package{}, err
	}
	pin := Package{Name: name, Version: version, Integrity: pack.Integrity, Registry: registry.String()}
	if err := pin.validate(); err != nil {
		return Package{}, err
	}
	err = publishBundle(ctx, publishRequest{pin: pin, npm: npm.Path, stage: stage, pack: pack.Filename, env: env, registryArgs: registryArgs(registry, name)})
	if err != nil {
		return Package{}, err
	}
	return pin, nil
}

func stageBundle(source fs.FS, stage, name, repository string) (string, int, error) {
	stageInfo, err := os.Stat(stage)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "deps web assets v1\n%q\n", repository)
	count := 0
	err = fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(stage, "dist", filepath.FromSlash(path))
		if entry.IsDir() {
			if entry.Name() == stageInfo.Name() {
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if os.SameFile(stageInfo, info) {
					return fs.SkipDir
				}
			}
			return os.Mkdir(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("web bundle contains non-regular file %q", path)
		}
		fileHash, err := copyAsset(source, path, target)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(sum, "%q %x\n", path, fileHash)
		count++
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	if count == 0 {
		return "", 0, fmt.Errorf("web bundle is empty")
	}
	version := fmt.Sprintf("0.0.0-bundle.h%x", sum.Sum(nil))
	manifest := map[string]any{
		"name": name, "version": version, "files": []string{"dist"},
	}
	if repository != "" {
		manifest["repository"] = map[string]string{"type": "git", "url": repository}
	}
	return version, count, writeJSON(filepath.Join(stage, "package.json"), manifest)
}

func copyAsset(source fs.FS, path, target string) ([]byte, error) {
	input, err := source.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(sum, output), input)
	closeErr := output.Close()
	if err != nil {
		return nil, err
	}
	return sum.Sum(nil), closeErr
}

type packageArchive struct {
	Filename  string `json:"filename"`
	Integrity string `json:"integrity"`
	Files     []struct {
		Path string `json:"path"`
	} `json:"files"`
}

func packBundle(ctx context.Context, npm string, env []string, stage string, fileCount int) (packageArchive, error) {
	data, err := toolOutput(ctx, npm, env, stage, "pack", "--json", "--ignore-scripts")
	if err != nil {
		return packageArchive{}, err
	}
	var packs []packageArchive
	if err := json.Unmarshal(data, &packs); err != nil {
		return packageArchive{}, fmt.Errorf("read npm pack response: %w", err)
	}
	if len(packs) != 1 || filepath.Base(packs[0].Filename) != packs[0].Filename || len(packs[0].Files) != fileCount+1 {
		return packageArchive{}, fmt.Errorf("npm pack did not archive all %d web asset files", fileCount)
	}
	return packs[0], nil
}

type publishRequest struct {
	pin               Package
	npm, stage, pack  string
	env, registryArgs []string
}

func publishBundle(ctx context.Context, request publishRequest) error {
	args := append([]string{"publish", "./" + request.pack, "--ignore-scripts", "--tag=bundle"}, request.registryArgs...)
	if _, err := toolOutput(ctx, request.npm, request.env, request.stage, args...); err != nil {
		// npm registries reject re-publishing an immutable version. Accept a retry
		// only when the registry confirms it already holds this exact archive.
		spec := request.pin.Name + "@" + request.pin.Version
		args := append([]string{"view", spec, "dist.integrity", "--json", "--prefer-online"}, request.registryArgs...)
		data, lookupErr := toolOutput(ctx, request.npm, request.env, request.stage, args...)
		var integrity string
		if lookupErr != nil || json.Unmarshal(data, &integrity) != nil || integrity != request.pin.Integrity {
			return err
		}
	}
	return nil
}

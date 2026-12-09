package webassets

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Cache installs a locally built bundle in the configured pnpm store and returns its pin.
func Cache(name string, opts PublishOptions) (Package, error) {
	if err := validateName(name); err != nil {
		return Package{}, err
	}
	if opts.Directory == "" {
		return Package{}, fmt.Errorf("caching assets requires a build directory")
	}
	registry, err := registryURL(opts.Registry)
	if err != nil {
		return Package{}, err
	}
	userOpts, store, err := userStore(opts.Options)
	if err != nil {
		return Package{}, err
	}
	if err := os.MkdirAll(store.cacheDir(), 0o755); err != nil {
		return Package{}, err
	}
	stage, err := os.MkdirTemp(store.cacheDir(), ".pack-")
	if err != nil {
		return Package{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	version, count, err := stageBundle(os.DirFS(opts.Directory), stage, name, opts.Repository)
	if err != nil {
		return Package{}, err
	}
	npm, environment, err := userOpts.packageManager(opts.ctx(), "npm")
	if err != nil {
		return Package{}, err
	}
	archive, err := packBundle(opts.ctx(), npm.Path, environment.Apply(os.Environ()), stage, count)
	if err != nil {
		return Package{}, err
	}
	pkg := Package{Name: name, Version: version, Integrity: archive.Integrity, Registry: opts.Registry}
	target := store.target(pkg, registry.String())
	if err := pkg.validate(); err != nil {
		return Package{}, err
	}
	if _, err := store.openCached(pkg, ""); !errors.Is(err, fs.ErrNotExist) {
		return pkg, err
	}
	return pkg, installPackage(opts.ctx(), installRequest{
		pkg: pkg, target: target, pnpm: store.pnpm, env: store.env, registry: registry.String(), store: store.root,
		archive: filepath.Join(stage, archive.Filename),
	})
}

func userStore(opts Options) (Options, packageStore, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Options{}, packageStore{}, err
	}
	opts.Directory = home
	store, err := openStore(opts)
	return opts, store, err
}

// OpenLocal checks the active pnpm store. With RecoveryTag, it remembers a verified registry replacement after a miss.
func OpenLocal(pkg Package, opts Options) (Bundle, error) {
	if err := validateName(pkg.Name); err != nil {
		return Bundle{}, err
	}
	if pkg.Version != "" || pkg.Integrity != "" {
		if err := pkg.validate(); err != nil {
			return Bundle{}, err
		}
	}
	opts, store, err := userStore(opts)
	if err != nil {
		return Bundle{}, err
	}
	if pkg.Version != "" {
		result, err := store.openCached(pkg, opts.Root)
		if !errors.Is(err, fs.ErrNotExist) || opts.RecoveryTag == "" {
			return result, err
		}
	}
	if opts.RecoveryTag == "" {
		return Bundle{}, fmt.Errorf("a package pin or recovery tag is required for %s", pkg.Name)
	}
	return store.recover(pkg, opts)
}

func (s packageStore) openCached(pkg Package, root string) (Bundle, error) {
	registry, err := registryURL(pkg.Registry)
	if err != nil {
		return Bundle{}, err
	}
	dir := s.target(pkg, registry.String())
	if _, err := os.Stat(dir); err != nil {
		return Bundle{}, err
	}
	files, err := openPackageFiles(packageDir(dir, pkg.Name), root)
	if err != nil {
		return Bundle{}, fmt.Errorf("cached web bundle %s@%s is invalid: %v", pkg.Name, pkg.Version, err)
	}
	return Bundle{Files: files, Pin: pkg}, nil
}

func (s packageStore) recover(original Package, opts Options) (Bundle, error) {
	key := sha256.Sum256([]byte(original.Registry + "\x00" + original.Name + "\x00" + original.Version + "\x00" + original.Integrity + "\x00" + opts.RecoveryTag))
	selection := filepath.Join(s.cacheDir(), fmt.Sprintf("recovery-%x.json", key))
	data, err := os.ReadFile(selection)
	if err == nil {
		var pin Package
		if err := json.Unmarshal(data, &pin); err != nil {
			return Bundle{}, fmt.Errorf("read web asset recovery pin %s: %w", selection, err)
		}
		if err := pin.validate(); err != nil {
			return Bundle{}, err
		}
		if pin.Name != original.Name || pin.Registry != original.Registry {
			return Bundle{}, fmt.Errorf("web asset recovery pin %s is for a different package or registry", selection)
		}
		bundle, err := s.openCached(pin, opts.Root)
		if !errors.Is(err, fs.ErrNotExist) {
			return bundle, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Bundle{}, err
	}
	opts.Tag = opts.RecoveryTag
	pin, err := resolveTag(Package{Name: original.Name, Registry: original.Registry}, opts)
	if err != nil {
		return Bundle{}, err
	}
	if _, err := s.resolve(pin, opts); err != nil {
		return Bundle{}, err
	}
	bundle, err := s.openCached(pin, opts.Root)
	if err != nil {
		return Bundle{}, err
	}
	return bundle, saveRecoveryPin(selection, pin)
}

func saveRecoveryPin(path string, pin Package) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".recovery-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := errors.Join(json.NewEncoder(file).Encode(pin), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

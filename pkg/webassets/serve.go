package webassets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/flanksource/deps/pkg/installer"
	"github.com/flanksource/deps/pkg/types"
)

// Package pins the registry name, version, and tarball integrity of a web bundle.
type Package struct {
	Name      string `json:"package"`
	Version   string `json:"version"`
	Integrity string `json:"integrity"`
	Registry  string `json:"registry,omitempty"`
}

type Options struct {
	// Context controls setup and the lifetime of the Vite process in dev mode.
	Context context.Context
	Dev     bool
	// Directory is the Vite project directory. It defaults to the working directory.
	Directory string
	// Root is the web directory within an installed package. It defaults to dist.
	Root string
	// Tag selects a version and its integrity from an npm distribution tag.
	Tag         string
	RecoveryTag string
	// Checkout selects the package pin from the application's Git history.
	Checkout *CheckoutOptions
	// ViteURL proxies an existing loopback Vite server in development mode.
	ViteURL string
	// Embedded contains index.html at its root and takes precedence over the registry.
	Embedded fs.FS
	// Binary is the application name WEB_ASSETS_BASE substitutes for {binary}; it
	// defaults to the running executable's name.
	Binary string
	// Pinned ignores WEB_ASSETS_BASE, so only the requested sources are used.
	Pinned bool
	// DevEnv contains KEY=value entries for the Vite process.
	DevEnv    []string
	Output    io.Writer
	Config    *types.DepsConfig
	Installer installer.InstallOptions
}

// Bundle is a resolved web asset filesystem and the package pin used to load it.
type Bundle struct {
	Files fs.FS
	Pin   Package
	// Release contains the manifest when the pin was selected from a checkout.
	Release *Release
}

// Serve prepares a web bundle or starts Vite and returns a handler to mount on a Go server.
func Serve(pkg Package, opts Options) (http.Handler, error) {
	if opts.Dev {
		if opts.ViteURL != "" {
			return proxyVite(opts.ViteURL)
		}
		return serveDev(opts)
	}
	bundle, err := Open(pkg, opts)
	if err != nil {
		return nil, err
	}
	return staticHandler(bundle.Files)
}

func proxyVite(origin string) (http.Handler, error) {
	target, err := url.Parse(origin)
	if err != nil || target.Scheme != "http" || target.Port() == "" || target.User != nil ||
		(target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" ||
		(target.Hostname() != "localhost" && !net.ParseIP(target.Hostname()).IsLoopback()) {
		return nil, fmt.Errorf("existing Vite server must be a loopback HTTP origin with a port")
	}
	return httputil.NewSingleHostReverseProxy(target), nil
}

// Open resolves the asset filesystem without requiring an HTML entry point.
func Open(pkg Package, opts Options) (Bundle, error) {
	if bundle, ok, err := openWebAssetsBase(opts); ok || err != nil {
		return bundle, err
	}
	var release *Release
	if opts.Checkout != nil {
		if pkg != (Package{}) || opts.Tag != "" || opts.Embedded != nil {
			return Bundle{}, fmt.Errorf("checkout selection cannot be combined with a package pin, registry tag, or embedded assets")
		}
		selected, err := ResolveAssetRelease(opts.ctx(), *opts.Checkout)
		if err != nil {
			return Bundle{}, err
		}
		pkg, release = selected.Asset, &selected
	}
	if opts.Embedded != nil {
		return Bundle{Files: opts.Embedded, Pin: pkg}, nil
	}
	if opts.Root != "" && !fs.ValidPath(opts.Root) {
		return Bundle{}, fmt.Errorf("invalid web bundle root %q", opts.Root)
	}
	if opts.Tag != "" {
		var err error
		pkg, err = resolveTag(pkg, opts)
		if err != nil {
			return Bundle{}, err
		}
	}
	dir, err := resolvePackage(pkg, opts)
	if err != nil {
		return Bundle{}, err
	}
	assets, err := openPackageFiles(dir, opts.Root)
	return Bundle{Files: assets, Pin: pkg, Release: release}, err
}

func openPackageFiles(dir, root string) (fs.FS, error) {
	if root == "" {
		root = "dist"
	}
	if !fs.ValidPath(root) {
		return nil, fmt.Errorf("invalid web bundle root %q", root)
	}
	assets, err := fs.Sub(os.DirFS(dir), root)
	if err != nil {
		return nil, err
	}
	info, err := fs.Stat(assets, ".")
	if err != nil {
		return nil, fmt.Errorf("open web bundle root %s: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("web bundle root %s must be a directory", root)
	}
	return assets, nil
}

func staticHandler(assets fs.FS) (http.Handler, error) {
	info, err := fs.Stat(assets, "index.html")
	if err != nil {
		return nil, fmt.Errorf("open web bundle index.html: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("web bundle index.html must be a regular file")
	}
	files := http.FileServerFS(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			strings.Contains(r.Header.Get("Accept"), "text/html") && path.Ext(r.URL.Path) == "" {
			name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
			if _, err := fs.Stat(assets, name); name != "" && errors.Is(err, fs.ErrNotExist) {
				r = r.Clone(r.Context())
				r.URL.Path, r.URL.RawPath = "/", ""
			}
		}
		files.ServeHTTP(w, r)
	}), nil
}

package webassets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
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
	// Embedded contains index.html at its root and takes precedence over the registry.
	Embedded fs.FS
	// DevEnv contains KEY=value entries for the Vite process.
	DevEnv    []string
	Output    io.Writer
	Config    *types.DepsConfig
	Installer installer.InstallOptions
}

// Serve prepares a web bundle or starts Vite and returns a handler to mount on a Go server.
func Serve(pkg Package, opts Options) (http.Handler, error) {
	if opts.Dev {
		return serveDev(opts)
	}
	if opts.Embedded != nil {
		return staticHandler(opts.Embedded)
	}
	root := opts.Root
	if root == "" {
		root = "dist"
	}
	if !fs.ValidPath(root) {
		return nil, fmt.Errorf("invalid web bundle root %q", root)
	}
	dir, err := resolvePackage(pkg, opts)
	if err != nil {
		return nil, err
	}
	assets, err := fs.Sub(os.DirFS(dir), root)
	if err != nil {
		return nil, err
	}
	return staticHandler(assets)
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

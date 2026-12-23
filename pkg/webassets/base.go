package webassets

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WebAssetsBaseEnv names a directory template of locally built bundles shared
// by several applications, such as /cache/{binary}/.bin/web-assets; {binary}
// is the application's name (Options.Binary). An application without a
// directory there keeps its normal asset sources.
const WebAssetsBaseEnv = "WEB_ASSETS_BASE"

// openWebAssetsBase opens the bundle WEB_ASSETS_BASE selects for this
// application; ok is false when the variable is unset or holds no directory
// for it.
func openWebAssetsBase(opts Options) (bundle Bundle, ok bool, err error) {
	base := os.Getenv(WebAssetsBaseEnv)
	if base == "" || opts.Pinned {
		return Bundle{}, false, nil
	}
	dir := strings.ReplaceAll(base, "{binary}", webAssetsBaseBinary(opts))
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return Bundle{}, false, nil
	} else if err != nil {
		return Bundle{}, false, fmt.Errorf("%s %s: %w", WebAssetsBaseEnv, dir, err)
	}
	files, err := openPackageFiles(dir, opts.Root)
	if err != nil {
		return Bundle{}, false, fmt.Errorf("%s %s: %w", WebAssetsBaseEnv, dir, err)
	}
	return Bundle{Files: files}, true, nil
}

func webAssetsBaseBinary(opts Options) string {
	if opts.Binary != "" {
		return opts.Binary
	}
	return strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
}

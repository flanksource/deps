package webassets

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
)

// BuildInputs declares the files and settings used to produce a web bundle.
type BuildInputs struct {
	Paths  []string          `json:"paths"`
	Values map[string]string `json:"values"`
}

// FingerprintInputs returns a stable SHA-256 build cache key for the declared inputs.
// Paths are slash-separated, relative to fsys. Declare a symlink's target file
// separately when its contents also affect the build.
func FingerprintInputs(fsys fs.FS, inputs BuildInputs) (string, error) {
	if fsys == nil || len(inputs.Paths) == 0 {
		return "", fmt.Errorf("fingerprint web assets: a filesystem and at least one input path are required")
	}
	digest := sha256.New()
	fmt.Fprintln(digest, "deps-web-asset-inputs-v1")
	if len(inputs.Values) != 0 {
		if err := json.NewEncoder(digest).Encode(inputs.Values); err != nil {
			return "", fmt.Errorf("fingerprint build settings: %w", err)
		}
	}
	paths := slices.Compact(slices.Sorted(slices.Values(inputs.Paths)))
	for _, path := range paths {
		if !fs.ValidPath(path) {
			return "", fmt.Errorf("fingerprint input %q: invalid path", path)
		}
		info, err := fs.Lstat(fsys, path)
		if err != nil {
			return "", fmt.Errorf("fingerprint input %q: %w", path, err)
		}
		switch {
		case info.Mode().IsRegular():
			data, err := fs.ReadFile(fsys, path)
			if err != nil {
				return "", fmt.Errorf("fingerprint input %q: %w", path, err)
			}
			fmt.Fprintf(digest, "file %q %x\n", path, sha256.Sum256(data))
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := fs.ReadLink(fsys, path)
			if err != nil {
				return "", fmt.Errorf("fingerprint input %q: %w", path, err)
			}
			fmt.Fprintf(digest, "link %q %q\n", path, target)
		default:
			return "", fmt.Errorf("fingerprint input %q: expected a file or symbolic link", path)
		}
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

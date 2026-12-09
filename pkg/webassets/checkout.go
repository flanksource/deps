package webassets

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// CheckoutOptions locates the Go checkout and its web asset release manifests.
type CheckoutOptions struct {
	// Directory is the starting directory for Git root discovery. It defaults to the working directory.
	Directory string
	// SourceDirectory is an alternate starting directory, such as the caller's Go source directory.
	SourceDirectory string
	// Module restricts discovery to a Git root with this Go module path.
	Module string
	// Revision defaults to the Go binary's vcs.revision when available, otherwise HEAD.
	Revision string
	// ManifestPath is relative to the repository root and defaults to internal/webassets/assets-release.json.
	ManifestPath string
	// Remote optionally discovers missing tags on a public GitHub remote when no local tag matches.
	Remote string
}

// Release records the source commit and exact asset package for an application release.
type Release struct {
	Version            string            `json:"version"`
	SourceCommit       string            `json:"source_commit"`
	BundleSourceCommit string            `json:"bundle_source_commit,omitempty"`
	Asset              Package           `json:"asset"`
	Inputs             map[string]string `json:"inputs,omitempty"`
}

// ErrNoAssetRelease indicates that no release manifest matched the checkout.
var ErrNoAssetRelease = errors.New("no published web assets match the checkout")

// ResolveAssetRelease returns the newest stable asset release on the checkout's ancestry.
func ResolveAssetRelease(ctx context.Context, opts CheckoutOptions) (Release, error) {
	manifest := cmp.Or(opts.ManifestPath, "internal/webassets/assets-release.json")
	if manifest == "." || !fs.ValidPath(manifest) || strings.Contains(manifest, "\\") {
		return Release{}, fmt.Errorf("invalid asset manifest path %q", manifest)
	}
	root, err := checkoutRoot(ctx, opts)
	if err != nil {
		return Release{}, err
	}
	revision := cmp.Or(opts.Revision, buildRevision())
	head, err := toolOutput(ctx, "git", nil, root, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return Release{}, fmt.Errorf("resolve checkout revision %q: %w", revision, err)
	}
	checkout := assetCheckout{root: root, manifest: manifest, head: strings.TrimSpace(string(head))}
	local, err := toolOutput(ctx, "git", nil, root, "tag", "--list", "v*")
	if err != nil {
		return Release{}, err
	}
	tags := strings.Fields(string(local))
	release, err := checkout.latest(ctx, tags, assetManifestSource{read: checkout.localManifest})
	if errors.Is(err, ErrNoAssetRelease) && opts.Remote != "" {
		return checkout.upstreamRelease(ctx, opts.Remote, tags)
	}
	return release, err
}

func checkoutRoot(ctx context.Context, opts CheckoutOptions) (string, error) {
	dir, err := commandDirectory(opts.Directory)
	if err != nil {
		return "", err
	}
	dirs := []string{dir}
	if opts.SourceDirectory != "" && opts.SourceDirectory != dir {
		dirs = append(dirs, opts.SourceDirectory)
	}
	var failures []error
	for _, start := range dirs {
		out, err := toolOutput(ctx, "git", nil, start, "rev-parse", "--show-toplevel")
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", start, err))
			continue
		}
		root := strings.TrimSpace(string(out))
		if opts.Module == "" {
			return root, nil
		}
		module, err := os.ReadFile(filepath.Join(root, "go.mod"))
		if err != nil {
			failures = append(failures, fmt.Errorf("read Go module at %s: %w", root, err))
			continue
		}
		if modfile.ModulePath(module) == opts.Module {
			return root, nil
		}
		failures = append(failures, fmt.Errorf("%s is outside Go module %s", start, opts.Module))
	}
	return "", fmt.Errorf("locate asset source checkout: %w", errors.Join(failures...))
}

func buildRevision() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "HEAD"
}

type assetCheckout struct {
	root     string
	manifest string
	head     string
}

func (c assetCheckout) localManifest(ctx context.Context, tag string) ([]byte, error) {
	ref := "refs/tags/" + tag
	entry, err := toolOutput(ctx, "git", nil, c.root, "--literal-pathspecs", "ls-tree", "--name-only", ref, "--", c.manifest)
	if err != nil || len(entry) == 0 {
		return nil, err
	}
	data, err := toolOutput(ctx, "git", nil, c.root, "show", ref+":"+c.manifest)
	if err == nil && len(data) == 0 {
		return nil, fmt.Errorf("empty web asset manifest for %s", tag)
	}
	return data, err
}

type assetManifestSource struct {
	read              func(context.Context, string) ([]byte, error)
	skipMissingSource bool
}

func (c assetCheckout) latest(ctx context.Context, tags []string, source assetManifestSource) (Release, error) {
	tags = slices.DeleteFunc(slices.Clone(tags), func(tag string) bool {
		return !semver.IsValid(tag) || semver.Prerelease(tag) != ""
	})
	slices.SortFunc(tags, func(a, b string) int { return semver.Compare(b, a) })
	for _, tag := range tags {
		data, err := source.read(ctx, tag)
		if err != nil {
			return Release{}, err
		}
		if data == nil {
			continue
		}
		release, err := parseAssetRelease(data, tag)
		if err != nil {
			return Release{}, err
		}
		var exit *exec.ExitError
		if source.skipMissingSource {
			_, err := toolOutput(ctx, "git", append(os.Environ(), "GIT_NO_LAZY_FETCH=1"), c.root, "cat-file", "-e", release.SourceCommit)
			if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
				continue
			}
			if err != nil {
				return Release{}, fmt.Errorf("check source object for %s: %w", tag, err)
			}
		}
		_, err = toolOutput(ctx, "git", nil, c.root, "merge-base", "--is-ancestor", release.SourceCommit, c.head)
		if err == nil {
			return release, nil
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return Release{}, fmt.Errorf("verify Git ancestry for %s; check that the checkout has this release's history: %w", tag, err)
		}
	}
	return Release{}, ErrNoAssetRelease
}

func parseAssetRelease(data []byte, tag string) (Release, error) {
	var release Release
	if err := json.Unmarshal(data, &release); err != nil {
		return Release{}, fmt.Errorf("read web asset manifest for %s: %w", tag, err)
	}
	sha, err := hex.DecodeString(release.SourceCommit)
	if err != nil || (len(sha) != 20 && len(sha) != 32) || release.Version != tag {
		return Release{}, fmt.Errorf("invalid release version or source commit in web asset manifest for %s", tag)
	}
	if err := release.Asset.validate(); err != nil {
		return Release{}, fmt.Errorf("invalid web asset pin for %s: %w", tag, err)
	}
	return release, nil
}

package npm

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/flanksource/deps/pkg/checksum"
	depshttp "github.com/flanksource/deps/pkg/http"
	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	"github.com/flanksource/deps/pkg/version"
)

const registryURL = "https://registry.npmjs.org"

type Manager struct {
	client   *http.Client
	registry string
}

func init() {
	manager.Register(New())
}

// New returns a manager for the public npm registry.
func New() *Manager {
	return &Manager{client: depshttp.GetHttpClient(), registry: registryURL}
}

// NodeEngine returns the engines.node requirement a published package version
// declares, or "" when it declares none.
func (m *Manager) NodeEngine(ctx context.Context, name, requested string) (string, error) {
	var metadata struct {
		Version string `json:"version"`
		Engines struct {
			Node string `json:"node"`
		} `json:"engines"`
	}
	if err := m.getMetadata(ctx, url.PathEscape(name)+"/"+url.PathEscape(requested), &metadata); err != nil {
		return "", err
	}
	if metadata.Version != requested {
		return "", fmt.Errorf("npm metadata for %s@%s returned version %q", name, requested, metadata.Version)
	}
	return strings.TrimSpace(metadata.Engines.Node), nil
}

func (*Manager) Name() string { return "npm" }

// SupportedOS lists the operating systems supported by the npm installer.
func SupportedOS() []string { return []string{"darwin", "linux"} }

func (m *Manager) DiscoverLatestVersion(ctx context.Context, pkg types.Package, _ platform.Platform) (types.Version, error) {
	var tagged struct {
		Version string `json:"version"`
	}
	if err := m.getMetadata(ctx, url.PathEscape(pkg.Name)+"/latest", &tagged); err != nil {
		return types.Version{}, err
	}
	if !version.LooksLikeExactVersion(tagged.Version) {
		return types.Version{}, fmt.Errorf("npm latest tag for %s returned invalid version %q", pkg.Name, tagged.Version)
	}
	return types.ParseVersion(tagged.Version, tagged.Version), nil
}

func (m *Manager) DiscoverVersions(ctx context.Context, pkg types.Package, _ platform.Platform, limit int) ([]types.Version, error) {
	var metadata struct {
		Versions map[string]json.RawMessage `json:"versions"`
	}
	if err := m.getMetadata(ctx, url.PathEscape(pkg.Name), &metadata); err != nil {
		return nil, err
	}
	versions := make([]types.Version, 0, len(metadata.Versions))
	for name := range metadata.Versions {
		versions = append(versions, types.ParseVersion(name, name))
	}
	return version.FinalizeDiscoveredVersions(versions, pkg, limit)
}

func (m *Manager) Resolve(ctx context.Context, pkg types.Package, requested string, plat platform.Platform) (*types.Resolution, error) {
	supported := SupportedOS()
	if !slices.Contains(supported, plat.OS) {
		return nil, &manager.ErrPlatformNotSupported{Package: pkg.Name, Platform: plat.String(), AvailablePlatforms: supported}
	}
	if pkg.Mode != "directory" {
		return nil, fmt.Errorf("npm package %s requires directory mode", pkg.Name)
	}
	var metadata struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := m.getMetadata(ctx, url.PathEscape(pkg.Name)+"/"+url.PathEscape(requested), &metadata); err != nil {
		return nil, err
	}
	if metadata.Version != requested || !strings.HasPrefix(metadata.Dist.Tarball, registryURL+"/") || !strings.HasSuffix(metadata.Dist.Tarball, ".tgz") {
		return nil, fmt.Errorf("unexpected npm distribution metadata for %s@%s", pkg.Name, requested)
	}
	encoded, hasSHA512 := strings.CutPrefix(metadata.Dist.Integrity, "sha512-")
	digest, err := base64.StdEncoding.DecodeString(encoded)
	if !hasSHA512 || err != nil || len(digest) != sha512.Size {
		return nil, fmt.Errorf("missing or invalid npm SHA-512 integrity for %s@%s", pkg.Name, requested)
	}
	return &types.Resolution{
		Package:     pkg,
		Version:     metadata.Version,
		Platform:    plat,
		DownloadURL: metadata.Dist.Tarball,
		Checksum:    checksum.FormatChecksum(hex.EncodeToString(digest), checksum.HashTypeSHA512),
		IsArchive:   true,
	}, nil
}

func (m *Manager) getMetadata(ctx context.Context, resource string, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.registry+"/"+resource, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.npm.install-v1+json")
	response, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch npm metadata for %s: %w", resource, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch npm metadata for %s: HTTP %d", resource, response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(result); err != nil {
		return fmt.Errorf("decode npm metadata for %s: %w", resource, err)
	}
	return nil
}

func (*Manager) PrepareArchive(ctx context.Context, resolution *types.Resolution, archive, directory string) error {
	if current := (platform.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}); current != resolution.Platform {
		return fmt.Errorf("install %s for %s: npm must run on the target platform (current platform is %s)", resolution.Package.Name, resolution.Platform, current)
	}

	archive, err := filepath.Abs(archive)
	if err != nil {
		return fmt.Errorf("resolve npm tarball path: %w", err)
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("resolve npm install directory: %w", err)
	}
	cmd := exec.CommandContext(ctx, "npm", "install", "--prefix", directory, "--no-global", "--no-save",
		"--no-package-lock", "--ignore-scripts", "--no-audit", "--no-fund", "--engine-strict", "--", archive)
	cmd.Dir = directory
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("install npm tarball (requires compatible Node.js and npm on PATH): %w\n%s", err, output)
	}
	return nil
}

func (*Manager) Install(context.Context, *types.Resolution, types.InstallOptions) error {
	return fmt.Errorf("npm packages install through the archive pipeline")
}

func (m *Manager) GetChecksums(ctx context.Context, pkg types.Package, requested string) (map[string]string, error) {
	resolution, err := m.Resolve(ctx, pkg, requested, platform.Current())
	if err != nil {
		return nil, err
	}
	return map[string]string{filepath.Base(resolution.DownloadURL): resolution.Checksum}, nil
}

func (*Manager) Verify(context.Context, string, types.Package) (*types.InstalledInfo, error) {
	return nil, fmt.Errorf("npm package versions are checked through their installed launchers")
}

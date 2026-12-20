package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/commons/logger"
	"github.com/flanksource/deps/pkg/checksum"
	depshttp "github.com/flanksource/deps/pkg/http"
	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/platform"
	depstemplate "github.com/flanksource/deps/pkg/template"
	"github.com/flanksource/deps/pkg/types"
	versionpkg "github.com/flanksource/deps/pkg/version"
	"github.com/google/go-github/v57/github"
)

// GitHubReleaseManager implements the PackageManager interface for GitHub releases
type GitHubReleaseManager struct{}

// NewGitHubReleaseManager creates a new GitHub release manager.
func NewGitHubReleaseManager() *GitHubReleaseManager {
	return &GitHubReleaseManager{}
}

// REST API response types

// restRelease represents a GitHub release from REST API
type restRelease struct {
	ID              int64       `json:"id"`
	TagName         string      `json:"tag_name"`
	Name            string      `json:"name"`
	Prerelease      bool        `json:"prerelease"`
	Draft           bool        `json:"draft"`
	Immutable       bool        `json:"immutable"`
	PublishedAt     time.Time   `json:"published_at"`
	Assets          []restAsset `json:"assets"`
	Author          *restUser   `json:"author,omitempty"`
	TargetCommitish string      `json:"target_commitish,omitempty"`
}

// restAsset represents a release asset from REST API (includes digest field)
type restAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"` // "sha256:..." - available in REST API
	Size               int    `json:"size"`
	ContentType        string `json:"content_type"`
}

// restUser represents a GitHub user from REST API
type restUser struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

// Internal structs for release data

// ReleaseInfo represents a GitHub release with its assets
type ReleaseInfo struct {
	TagName         string
	PublishedAt     time.Time
	IsPrerelease    bool
	TargetCommitish string
	Assets          []AssetInfo
}

// AssetInfo represents a GitHub release asset with its digest
type AssetInfo struct {
	Name               string
	BrowserDownloadURL string
	ID                 int64
	SHA256             string
}

// Name returns the manager identifier
func (m *GitHubReleaseManager) Name() string {
	return "github_release"
}

// DiscoverVersions returns the most recent versions from GitHub using git HTTP protocol.
// Falls back to REST API if git HTTP fails.
func (m *GitHubReleaseManager) DiscoverVersions(ctx context.Context, pkg types.Package, plat platform.Platform, limit int) ([]types.Version, error) {
	if pkg.Repo == "" {
		return nil, fmt.Errorf("repo is required for GitHub releases")
	}

	parts := strings.Split(pkg.Repo, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo format: %s (expected owner/repo)", pkg.Repo)
	}
	owner, repo := parts[0], parts[1]

	// Skip semver filtering if version_expr will transform the tags
	opts := DiscoverVersionsViaGitOptions{
		SkipSemverFilter: pkg.VersionExpr != "",
	}

	var versions []types.Version
	var err error
	if len(manager.GetReleaseFilters(ctx)) > 0 {
		versions, err = m.discoverVersionsViaREST(ctx, owner, repo, limit)
	} else {
		versions, err = DiscoverVersionsViaGitWithFallback(ctx, owner, repo, limit, func() ([]types.Version, error) {
			return m.discoverVersionsViaREST(ctx, owner, repo, limit)
		}, opts)
	}
	if err != nil {
		return nil, err
	}

	// Apply version expression filtering if specified
	if pkg.VersionExpr != "" {
		filteredVersions, err := versionpkg.ApplyVersionExpr(versions, pkg.VersionExpr)
		if err != nil {
			return nil, fmt.Errorf("failed to apply version_expr for %s: %w", pkg.Name, err)
		}
		versions = filteredVersions
		// Re-sort after transformation since version strings may have changed
		versionpkg.SortVersions(versions)
	}

	// Filter out versions that are not valid semantic versions after transformation
	versions = versionpkg.FilterToValidSemver(versions)

	// Apply limit if specified (git HTTP returns all, so we need to limit)
	if limit > 0 && len(versions) > limit {
		versions = versions[:limit]
	}

	return versions, nil
}

// discoverVersionsViaREST fetches versions using GitHub REST API (fallback method)
func (m *GitHubReleaseManager) discoverVersionsViaREST(ctx context.Context, owner, repo string, limit int) ([]types.Version, error) {
	perPage := limit
	releaseFilters := manager.GetReleaseFilters(ctx)
	if len(releaseFilters) > 0 {
		perPage = 100
	}
	if perPage <= 0 || perPage > 100 {
		perPage = 100
	}

	endpoint := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", owner, repo, perPage)
	var releases []restRelease
	if err := GetClient().RESTRequest(ctx, "GET", endpoint, &releases); err != nil {
		return nil, fmt.Errorf("failed to list releases for %s/%s: %w", owner, repo, err)
	}

	var versions []types.Version
	for _, release := range releases {
		if release.Draft || !releaseMatchesFilters(release, releaseFilters) {
			continue // Skip draft releases
		}
		v := types.ParseVersion(versionpkg.Normalize(release.TagName), release.TagName)
		v.Published = release.PublishedAt
		v.Prerelease = isPrerelease(release)
		if release.TargetCommitish != "" {
			v.SHA = release.TargetCommitish
		}
		versions = append(versions, v)
	}

	// Sort versions in descending order (newest first)
	versionpkg.SortVersions(versions)

	return versions, nil
}

// Resolve gets the download URL and metadata for a specific version and platform
func (m *GitHubReleaseManager) Resolve(ctx context.Context, pkg types.Package, version string, plat platform.Platform) (*types.Resolution, error) {
	parts := strings.Split(pkg.Repo, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo format: %s", pkg.Repo)
	}
	owner, repo := parts[0], parts[1]

	// A commit pins the tag; immutability pins the release assets behind it.
	if versionpkg.IsCommitSHA(version) {
		return m.resolveCommit(manager.WithRequireImmutable(ctx, true), pkg, owner, repo, version, plat)
	}

	assetFilters := manager.GetAssetFilters(ctx)
	releaseFilters := manager.GetReleaseFilters(ctx)
	// Only REST release metadata carries filters' targets and the immutable flag, so the
	// no-API, rate-limit and go-github fallbacks are off when either is in play.
	hasFilters := len(assetFilters) > 0 || len(releaseFilters) > 0 || manager.GetRequireImmutable(ctx)
	if manager.GetRequireImmutable(ctx) && pkg.URLTemplate != "" {
		return nil, fmt.Errorf("%s uses url_template, so its download cannot be verified against an immutable GitHub release", pkg.Name)
	}

	// No-API fast path: deterministic asset pattern + checksum_file => no REST API call,
	// for both latest (tag via redirect) and pinned versions.
	if !hasFilters && m.canResolveWithoutAPI(pkg, plat) {
		if resolution, err := m.resolveWithoutAPI(ctx, pkg, owner, repo, version, plat); err == nil {
			logger.V(3).Infof("Resolved %s@%s without REST API", pkg.Name, version)
			return resolution, nil
		} else {
			logger.V(3).Infof("No-API resolution failed for %s@%s: %v, falling back to REST API", pkg.Name, version, err)
		}
	}

	// Fast path for "latest": resolve the tag via redirect (no API) so the REST call is
	// only for the asset list + digest, never the tag.
	var tagName string
	if version == "latest" && pkg.URLTemplate == "" {
		var release *restRelease
		var err error
		if len(releaseFilters) > 0 {
			release, err = m.fetchLatestMatchingRelease(ctx, owner, repo, false)
		} else {
			endpoint := "latest"
			if tag, redirectErr := ResolveLatestTagViaRedirect(ctx, owner, repo); redirectErr == nil {
				endpoint = "tags/" + tag
				logger.V(3).Infof("Resolved %s/%s latest -> %s via redirect (tag without API)", owner, repo, tag)
			} else {
				logger.V(3).Infof("latest redirect failed for %s/%s: %v, using REST 'latest'", owner, repo, redirectErr)
			}
			release, err = m.fetchReleaseViaREST(ctx, owner, repo, endpoint)
		}
		if err == nil {
			resolution, buildErr := m.buildResolutionFromRelease(ctx, pkg, release, plat)
			if buildErr == nil {
				return resolution, nil
			}
			if isTerminalBuildError(buildErr) {
				return nil, buildErr
			}
			// REST fetched the release but couldn't build resolution (asset not found)
			// Check if iteration is enabled
			if manager.IsAssetNotFoundError(buildErr) && manager.GetIterateVersions(ctx) > 0 {
				logger.V(3).Infof("Latest release has no matching assets, trying iteration through releases")
				return m.resolveLatestWithIteration(ctx, pkg, plat)
			}
			// Use the tag from REST for the fallback path
			logger.V(3).Infof("%v, using tag %s for fallback", buildErr, release.TagName)
			tagName = release.TagName
		} else {
			// Check for rate limit error - try fallback
			if isRateLimitError(err) {
				if hasFilters {
					return nil, fmt.Errorf("GitHub install filters require release metadata: %w", err)
				}
				return m.handleRateLimitFallback(ctx, pkg, version, plat, err)
			}
			logger.V(3).Infof("REST fast path failed: %v, falling back to normal path", err)
		}
	}

	// Fast path: use REST API for "stable" (first non-prerelease release)
	if version == "stable" && pkg.URLTemplate == "" {
		logger.V(3).Infof("Using REST API fast path for stable release of %s/%s", owner, repo)
		release, err := m.fetchLatestMatchingRelease(ctx, owner, repo, true)
		if err == nil {
			resolution, buildErr := m.buildResolutionFromRelease(ctx, pkg, release, plat)
			if buildErr == nil {
				resolution.Version = "stable"
				return resolution, nil
			}
			if isTerminalBuildError(buildErr) {
				return nil, buildErr
			}
			// Asset not found - automatically iterate for stable (no flag required)
			if manager.IsAssetNotFoundError(buildErr) {
				logger.V(3).Infof("Stable release has no matching assets, trying iteration through stable releases")
				return m.resolveStableWithIteration(ctx, pkg, plat)
			}
			logger.V(3).Infof("%v", buildErr)
			tagName = release.TagName
		} else {
			if isRateLimitError(err) {
				if hasFilters {
					return nil, fmt.Errorf("GitHub install filters require release metadata: %w", err)
				}
				return m.handleRateLimitFallback(ctx, pkg, version, plat, err)
			}
			logger.V(3).Infof("REST fast path failed: %v, falling back to normal path", err)
		}
	}

	// Fast path: try direct tag lookup using version as-is (user may have provided exact tag)
	if tagName == "" && version != "latest" && version != "stable" && pkg.URLTemplate == "" {
		logger.V(3).Infof("Trying direct tag lookup: %s", version)
		release, err := m.fetchReleaseViaREST(ctx, owner, repo, "tags/"+version)
		if err == nil {
			if !releaseMatchesFilters(*release, releaseFilters) {
				return nil, &manager.ErrVersionNotFound{Package: repo, Version: version}
			}
			resolution, buildErr := m.buildResolutionFromRelease(ctx, pkg, release, plat)
			if buildErr == nil {
				return resolution, nil
			}
			if isTerminalBuildError(buildErr) {
				return nil, buildErr
			}
			logger.V(3).Infof("Direct tag lookup found %s but failed to build resolution: %v", version, buildErr)
		}
		// 404 is expected if version isn't an exact tag, fall through to findReleaseByVersion
	}

	// Find the release tag by version (if not already determined by REST fast path)
	if tagName == "" {
		var err error
		tagName, err = m.findReleaseByVersion(ctx, owner, repo, version, pkg.VersionExpr)
		if err != nil {
			// Check for rate limit error - try fallback
			if isRateLimitError(err) {
				if hasFilters {
					return nil, fmt.Errorf("GitHub install filters require release metadata: %w", err)
				}
				return m.handleRateLimitFallback(ctx, pkg, version, plat, err)
			}
			// If it's a version not found error, enhance it with available versions
			if versionErr, ok := err.(*manager.ErrVersionNotFound); ok {
				return nil, m.enhanceErrorWithVersions(ctx, pkg, versionErr.Version, plat, err)
			}
			return nil, err
		}
	}

	// Try REST API for explicit versions (to get digest field in single call)
	// Skip if url_template is configured (custom download URLs)
	if pkg.URLTemplate == "" {
		logger.V(3).Infof("Using REST API for release %s/%s tag %s", owner, repo, tagName)
		release, restErr := m.fetchReleaseViaREST(ctx, owner, repo, "tags/"+tagName)
		if restErr == nil {
			resolution, buildErr := m.buildResolutionFromRelease(ctx, pkg, release, plat)
			if buildErr == nil {
				// Preserve the original requested version (not the tag)
				resolution.Version = version
				return resolution, nil
			}
			if isTerminalBuildError(buildErr) {
				return nil, buildErr
			}
			restErr = buildErr
			logger.V(3).Infof("REST API failed to build resolution: %v, falling back to go-github", buildErr)
		} else {
			logger.V(3).Infof("REST API failed: %v, falling back to go-github", restErr)
		}
		if manager.GetRequireImmutable(ctx) {
			return nil, fmt.Errorf("immutable release required for %s@%s, but REST release metadata is unavailable: %w", pkg.Repo, tagName, restErr)
		}
	}

	if version == "stable" && pkg.URLTemplate != "" && pkg.VersionFallback != "" {
		return m.resolveStableFromTemplate(ctx, pkg, tagName, plat)
	}

	// Fallback: use go-github library for URL template cases or when REST fails
	return m.resolveViaGoGitHub(ctx, pkg, version, tagName, plat)
}

// resolveStableFromTemplate resolves a package whose builds come from another project,
// which can publish them days after the release itself. Like other stable installs it
// steps back to the newest release that has a build.
func (m *GitHubReleaseManager) resolveStableFromTemplate(ctx context.Context, pkg types.Package, tagName string, plat platform.Platform) (*types.Resolution, error) {
	resolution, err := m.resolvePublishedTemplate(ctx, pkg, tagName, plat)
	if manager.IsAssetNotFoundError(err) {
		return m.resolveStableWithIteration(ctx, pkg, plat)
	}
	return resolution, err
}

func (m *GitHubReleaseManager) resolvePublishedTemplate(ctx context.Context, pkg types.Package, tagName string, plat platform.Platform) (*types.Resolution, error) {
	resolution, err := m.resolveViaGoGitHub(ctx, pkg, "stable", tagName, plat)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, resolution.DownloadURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid download address for %s@%s: %w", pkg.Name, tagName, err)
	}
	response, err := depshttp.GetHttpClient().Do(request)
	if err != nil {
		return nil, fmt.Errorf("failed to check %s@%s: %w", pkg.Name, tagName, err)
	}
	_ = response.Body.Close()
	// Only 404 says the build is missing; the download reports any other failure.
	if response.StatusCode == http.StatusNotFound {
		return nil, &manager.ErrAssetNotFound{
			Package: fmt.Sprintf("%s@%s", pkg.Name, tagName), AssetPattern: resolution.DownloadURL, Platform: plat.String(),
		}
	}
	return resolution, nil
}

// ErrReleaseNotImmutable is returned when an immutable release is required but the
// resolved release can still have its assets replaced.
type ErrReleaseNotImmutable struct {
	Repo string
	Tag  string
}

func (e *ErrReleaseNotImmutable) Error() string {
	return fmt.Sprintf("release %s of %s is not immutable; enable immutable releases on the repository and publish a new release", e.Tag, e.Repo)
}

// isTerminalBuildError reports whether no other release lookup or fallback can fix err.
func isTerminalBuildError(err error) bool {
	var platformErr *manager.ErrPlatformNotSupported
	var mutableErr *ErrReleaseNotImmutable
	return errors.As(err, &platformErr) || errors.As(err, &mutableErr)
}

// resolveCommit installs the release whose tag points at commit. Only REST release
// metadata is used, so the release's immutability is always checked.
func (m *GitHubReleaseManager) resolveCommit(ctx context.Context, pkg types.Package, owner, repo, commit string, plat platform.Platform) (*types.Resolution, error) {
	if pkg.URLTemplate != "" {
		return nil, fmt.Errorf("%s uses url_template, so a commit version cannot be verified against a GitHub release", pkg.Name)
	}
	tags, err := FindTagsByCommitViaGit(ctx, owner, repo, commit)
	if err != nil {
		return nil, fmt.Errorf("failed to list tags of %s/%s: %w", owner, repo, err)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("no tag in %s points at commit %s: %w", pkg.Repo, commit, &manager.ErrVersionNotFound{Package: pkg.Repo, Version: commit})
	}

	releaseFilters := manager.GetReleaseFilters(ctx)
	for _, tag := range tags {
		release, err := m.fetchReleaseViaREST(ctx, owner, repo, "tags/"+tag)
		if err != nil {
			if isRateLimitError(err) {
				return nil, fmt.Errorf("commit version %s requires release metadata: %w", commit, err)
			}
			logger.V(3).Infof("Tag %s at commit %s has no release: %v", tag, commit, err)
			continue
		}
		if release.Draft || !releaseMatchesFilters(*release, releaseFilters) {
			continue
		}
		return m.buildResolutionFromRelease(ctx, pkg, release, plat)
	}
	return nil, fmt.Errorf("no release for tags %v at commit %s: %w", tags, commit, &manager.ErrVersionNotFound{Package: pkg.Repo, Version: commit})
}

// fetchReleaseViaREST fetches a release using REST API (includes digest field).
// endpoint is either "latest" or "tags/{tagName}"
func (m *GitHubReleaseManager) fetchReleaseViaREST(ctx context.Context, owner, repo, endpoint string) (*restRelease, error) {
	url := fmt.Sprintf("/repos/%s/%s/releases/%s", owner, repo, endpoint)
	var release restRelease
	if err := GetClient().RESTRequest(ctx, "GET", url, &release); err != nil {
		return nil, err
	}
	return &release, nil
}

func (m *GitHubReleaseManager) fetchLatestMatchingRelease(ctx context.Context, owner, repo string, stableOnly bool) (*restRelease, error) {
	perPage := 20
	if len(manager.GetReleaseFilters(ctx)) > 0 {
		perPage = 100
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", owner, repo, perPage)
	var releases []restRelease
	if err := GetClient().RESTRequest(ctx, "GET", endpoint, &releases); err != nil {
		return nil, err
	}
	candidates := filterReleaseCandidates(releases, stableOnly, manager.GetReleaseFilters(ctx), 0)
	if !stableOnly {
		for i := range candidates {
			if !isPrerelease(candidates[i]) {
				return &candidates[i], nil
			}
		}
	}
	if len(candidates) > 0 {
		return &candidates[0], nil
	}
	return nil, fmt.Errorf("no matching releases found for %s/%s", owner, repo)
}

// buildResolutionFromRelease builds a Resolution from REST API release response
func (m *GitHubReleaseManager) buildResolutionFromRelease(ctx context.Context, pkg types.Package, release *restRelease, plat platform.Platform) (*types.Resolution, error) {
	if manager.GetRequireImmutable(ctx) && !release.Immutable {
		return nil, &ErrReleaseNotImmutable{Repo: pkg.Repo, Tag: release.TagName}
	}
	tagName := release.TagName
	version := versionpkg.Normalize(tagName)

	// Apply version_expr if configured to transform the version
	if pkg.VersionExpr != "" {
		testVer := types.Version{Tag: tagName, Version: version}
		transformed, err := versionpkg.ApplyVersionExpr([]types.Version{testVer}, pkg.VersionExpr)
		if err == nil && len(transformed) > 0 {
			version = transformed[0].Version
			logger.V(4).Infof("Applied version_expr: %s -> %s", tagName, version)
		}
	}

	// Apply version_fallback if configured
	if pkg.VersionFallback != "" {
		fallbackVer, fallbackTag, fbErr := versionpkg.EvaluateVersionFallback(pkg.VersionFallback, version, tagName, plat.OS, plat.Arch)
		if fbErr == nil {
			version = fallbackVer
			tagName = fallbackTag
		} else {
			logger.Warnf("Failed to evaluate version_fallback for %s: %v", pkg.Name, fbErr)
		}
	}

	assetFilters := manager.GetAssetFilters(ctx)
	templatedPattern := strings.Join(assetFilters, ",")
	selection := manager.AssetSelection{Platform: plat, PackageName: pkg.Name}

	var matched *restAsset
	if len(assetFilters) > 0 {
		matched = selectReleaseAsset(release.Assets, assetFilters, selection)
	} else {
		assetPattern, patternErr := manager.ResolveAssetPattern(pkg.AssetPatterns, plat, pkg.Name)
		if patternErr != nil {
			var platformErr *manager.ErrPlatformNotSupported
			if errors.As(patternErr, &platformErr) && len(pkg.AssetPatterns) > 0 {
				return nil, patternErr
			}
		}
		namedPattern := assetPattern != ""
		if assetPattern == "" {
			assetPattern = "{{.name}}-{{.os}}-{{.arch}}"
		}
		var err error
		templatedPattern, err = m.templateString(assetPattern, map[string]string{
			"name": pkg.Name, "version": version, "tag": tagName,
			"os": plat.OS, "arch": plat.Arch,
		})
		if err != nil {
			return nil, err
		}

		matched = selectAssetByPattern(release.Assets, templatedPattern, selection)

		// A pattern the package names is the only asset it takes: the release's one asset for
		// the platform may be another program's, such as the ocb builder in an
		// opentelemetry-collector-releases component release.
		if matched == nil && !namedPattern {
			assets := make([]manager.AssetInfo, len(release.Assets))
			for i, asset := range release.Assets {
				assets[i] = manager.AssetInfo{
					Name:        asset.Name,
					DownloadURL: asset.BrowserDownloadURL,
					SHA256:      stripChecksumPrefix(asset.Digest),
				}
			}
			filtered, filterErr := manager.FilterAssetsByPlatform(assets, plat.OS, plat.Arch)
			if filterErr == nil && len(filtered) == 1 {
				for i, asset := range release.Assets {
					if asset.Name == filtered[0].Name {
						matched = &release.Assets[i]
						break
					}
				}
			}
		}
	}

	if matched == nil {
		return nil, newAssetNotFoundError(pkg, tagName, templatedPattern, plat, release.Assets)
	}

	resolution := &types.Resolution{
		Package:     pkg,
		Version:     version,
		Platform:    plat,
		DownloadURL: matched.BrowserDownloadURL,
		IsArchive:   isArchiveFile(matched.Name),
		GitHubAsset: &types.GitHubAsset{
			Repo:        pkg.Repo,
			Tag:         tagName,
			AssetName:   matched.Name,
			AssetID:     matched.ID,
			DownloadURL: matched.BrowserDownloadURL,
		},
	}

	// Set checksum from digest if available
	if matched.Digest != "" {
		resolution.Checksum = matched.Digest // Already in "sha256:..." format from REST API
	}

	// Fall back to checksum_file when the asset has no digest.
	if resolution.Checksum == "" && pkg.ChecksumFile != "" {
		if checksumURL := m.buildChecksumURL(pkg, matched.Name, version, tagName, plat); checksumURL != "" {
			resolution.ChecksumURL = checksumURL
		}
	}

	if resolution.IsArchive {
		resolution.BinaryPath = m.guessBinaryPath(pkg, matched.Name, version, tagName, plat)
	}

	logger.Debugf("Resolved %s", resolution.Pretty().ANSI())
	return resolution, nil
}

// resolveViaGoGitHub uses the go-github library for URL template cases
func (m *GitHubReleaseManager) resolveViaGoGitHub(ctx context.Context, pkg types.Package, version, tagName string, plat platform.Platform) (*types.Resolution, error) {
	parts := strings.Split(pkg.Repo, "/")
	owner, repo := parts[0], parts[1]

	// Get the asset pattern for this platform or use fallback
	platformKey := plat.String()
	assetPattern := ""

	if pkg.AssetPatterns != nil {
		logger.V(4).Infof("Looking for asset pattern for platform: %s", platformKey)
		var err error
		assetPattern, err = manager.ResolveAssetPattern(pkg.AssetPatterns, plat)
		if err != nil {
			logger.V(4).Infof("Failed to resolve asset pattern: %v", err)
		} else {
			logger.V(4).Infof("Selected asset pattern: %s", assetPattern)
		}
	}

	if assetPattern == "" {
		assetPattern = "{{.name}}-{{.os}}-{{.arch}}"
	}

	// Apply version_expr to the tag to get the version for templating
	// For special constraints like "stable"/"latest", derive version from tagName
	versionForTemplate := version
	if pkg.VersionExpr != "" {
		testVer := types.Version{
			Tag:     tagName,
			Version: versionpkg.Normalize(tagName),
		}
		transformed, transformErr := versionpkg.ApplyVersionExpr([]types.Version{testVer}, pkg.VersionExpr)
		if transformErr == nil && len(transformed) > 0 {
			versionForTemplate = transformed[0].Version
			logger.V(4).Infof("Applied version_expr for templating: %s -> %s", tagName, versionForTemplate)
		}
	} else if version == "stable" || version == "latest" {
		// Special constraints should use the resolved tag for templating
		versionForTemplate = versionpkg.Normalize(tagName)
	} else {
		versionForTemplate = versionpkg.Normalize(version)
	}

	// Apply version_fallback if configured
	if pkg.VersionFallback != "" {
		fallbackVer, fallbackTag, fbErr := versionpkg.EvaluateVersionFallback(pkg.VersionFallback, versionForTemplate, tagName, plat.OS, plat.Arch)
		if fbErr == nil {
			versionForTemplate = fallbackVer
			tagName = fallbackTag
		} else {
			logger.Warnf("Failed to evaluate version_fallback for %s: %v", pkg.Name, fbErr)
		}
	}

	// Template the asset pattern
	templateData := map[string]string{
		"name":    pkg.Name,
		"version": versionForTemplate,
		"tag":     tagName,
		"os":      plat.OS,
		"arch":    plat.Arch,
	}

	templatedPattern, err := m.templateString(assetPattern, templateData)
	if err != nil {
		return nil, fmt.Errorf("failed to template asset pattern: %w", err)
	}

	selection := manager.AssetSelection{Platform: plat, PackageName: pkg.Name}

	var filteredAsset *restAsset
	if assetFilters := manager.GetAssetFilters(ctx); len(assetFilters) > 0 {
		release, fetchErr := m.fetchReleaseViaREST(ctx, owner, repo, "tags/"+tagName)
		if fetchErr != nil {
			return nil, fmt.Errorf("failed to fetch release assets for filtering: %w", fetchErr)
		}
		filteredAsset = selectReleaseAsset(release.Assets, assetFilters, selection)
		if filteredAsset == nil {
			return nil, newAssetNotFoundError(pkg, tagName, strings.Join(assetFilters, ","), plat, release.Assets)
		}
		templatedPattern = filteredAsset.Name
	}

	var downloadURL string
	var isArchive bool
	var githubAsset *types.GitHubAsset
	var assetSHA256 string
	if filteredAsset != nil {
		assetSHA256 = stripChecksumPrefix(filteredAsset.Digest)
		githubAsset = &types.GitHubAsset{
			Repo:        pkg.Repo,
			Tag:         tagName,
			AssetName:   filteredAsset.Name,
			AssetID:     filteredAsset.ID,
			DownloadURL: filteredAsset.BrowserDownloadURL,
		}
	}

	// Check if the templated pattern itself is a URL (URL override)
	if hasURLSchema(templatedPattern) {
		downloadURL = templatedPattern
		isArchive = isArchiveFile(templatedPattern)
	} else if pkg.URLTemplate != "" {
		// Normalize URL template to auto-append {{.asset}} if it ends with /
		urlTemplate := manager.NormalizeURLTemplate(pkg.URLTemplate)

		downloadURL, err = m.templateString(urlTemplate, map[string]string{
			"name":    pkg.Name,
			"version": depstemplate.NormalizeVersion(versionForTemplate),
			"tag":     tagName,
			"os":      plat.OS,
			"arch":    plat.Arch,
			"asset":   templatedPattern,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to template URL: %w", err)
		}
		isArchive = isArchiveFile(downloadURL)
	} else {
		matchedAsset := filteredAsset
		var release *restRelease
		if matchedAsset == nil {
			var fetchErr error
			release, fetchErr = m.fetchReleaseViaREST(ctx, owner, repo, "tags/"+tagName)
			if fetchErr != nil {
				return nil, fmt.Errorf("failed to fetch release: %w", fetchErr)
			}

			matchedAsset = selectAssetByPattern(release.Assets, templatedPattern, selection)
		}

		if matchedAsset == nil {
			// Fallback: filter by platform
			assets := make([]manager.AssetInfo, len(release.Assets))
			for i, a := range release.Assets {
				assets[i] = manager.AssetInfo{
					Name:        a.Name,
					DownloadURL: a.BrowserDownloadURL,
					SHA256:      stripChecksumPrefix(a.Digest),
				}
			}

			filtered, filterErr := manager.FilterAssetsByPlatform(assets, plat.OS, plat.Arch)
			if filterErr == nil && len(filtered) == 1 {
				downloadURL = filtered[0].DownloadURL
				isArchive = isArchiveFile(filtered[0].Name)
				assetSHA256 = filtered[0].SHA256
				githubAsset = &types.GitHubAsset{
					Repo:        pkg.Repo,
					Tag:         tagName,
					AssetName:   filtered[0].Name,
					DownloadURL: filtered[0].DownloadURL,
				}
				goto assetFound
			}

			// Create enhanced error
			availableAssetNames := make([]string, len(release.Assets))
			for i, a := range release.Assets {
				availableAssetNames[i] = a.Name
			}

			return nil, manager.EnhanceAssetNotFoundError(pkg.Name, templatedPattern, platformKey, availableAssetNames,
				&manager.ErrAssetNotFound{
					Package:         fmt.Sprintf("%s@%s", pkg.Name, tagName),
					AssetPattern:    templatedPattern,
					Platform:        platformKey,
					AvailableAssets: availableAssetNames,
				})
		}

		downloadURL = matchedAsset.BrowserDownloadURL
		isArchive = isArchiveFile(matchedAsset.Name)
		assetSHA256 = stripChecksumPrefix(matchedAsset.Digest)
		githubAsset = &types.GitHubAsset{
			Repo:        pkg.Repo,
			Tag:         tagName,
			AssetName:   matchedAsset.Name,
			AssetID:     matchedAsset.ID,
			DownloadURL: matchedAsset.BrowserDownloadURL,
		}
	}

assetFound:
	// versionForTemplate is what the download URL was built from, so it is what this
	// resolution is actually for — reporting "latest"/"stable" back would leave callers
	// with an alias they cannot compare or template against.
	resolution := &types.Resolution{
		Package:     pkg,
		Version:     versionForTemplate,
		Platform:    plat,
		DownloadURL: downloadURL,
		IsArchive:   isArchive,
		GitHubAsset: githubAsset,
	}

	if resolution.IsArchive {
		assetName := templatedPattern
		if githubAsset != nil {
			assetName = githubAsset.AssetName
		}
		resolution.BinaryPath = m.guessBinaryPath(pkg, assetName, versionForTemplate, tagName, plat)
	}

	if assetSHA256 != "" {
		logger.V(3).Infof("Using SHA256 digest from GitHub asset: %s", assetSHA256)
		resolution.Checksum = "sha256:" + assetSHA256
	}

	logger.Debugf("Resolved %s", resolution.Pretty().ANSI())
	return resolution, nil
}

// findReleaseByVersion finds a release tag by version using REST API
func (m *GitHubReleaseManager) findReleaseByVersion(ctx context.Context, owner, repo, targetVersion, versionExpr string) (string, error) {
	logger.V(3).Infof("GitHub fetching releases for %s/%s, looking for version: %s", owner, repo, targetVersion)

	// Fetch releases via REST API
	endpoint := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", owner, repo, releasesPerPage)
	var releases []restRelease
	if err := GetClient().RESTRequest(ctx, "GET", endpoint, &releases); err != nil {
		return "", fmt.Errorf("failed to list releases: %w", err)
	}

	logger.V(4).Infof("GitHub found %d releases, checking for version %s", len(releases), targetVersion)
	releaseFilters := manager.GetReleaseFilters(ctx)

	// Handle "latest" - return the first non-prerelease, or first release if all are prereleases
	if targetVersion == "latest" {
		for _, rel := range releases {
			if !isPrerelease(rel) && !rel.Draft && releaseMatchesFilters(rel, releaseFilters) {
				logger.V(3).Infof("Found latest stable release: %s", rel.TagName)
				return rel.TagName, nil
			}
		}
		// No stable releases found, return first non-draft release
		for _, rel := range releases {
			if !rel.Draft && releaseMatchesFilters(rel, releaseFilters) {
				logger.V(3).Infof("No stable releases, using first release: %s", rel.TagName)
				return rel.TagName, nil
			}
		}
		return "", fmt.Errorf("no releases found for %s/%s", owner, repo)
	}

	// Handle "stable" - return the first non-prerelease release only (never fall back to prereleases)
	if targetVersion == "stable" {
		for _, rel := range releases {
			if !isPrerelease(rel) && !rel.Draft && releaseMatchesFilters(rel, releaseFilters) {
				logger.V(3).Infof("Found stable release: %s", rel.TagName)
				return rel.TagName, nil
			}
		}
		return "", &manager.ErrVersionNotFound{
			Package: repo,
			Version: targetVersion,
		}
	}

	// A resolved version can be older than the newest page, e.g. a previous ClickHouse minor
	// series sits behind hundreds of newer patch releases.
	for page := 1; ; page++ {
		if tag := matchReleaseTag(releases, targetVersion, versionExpr, releaseFilters); tag != "" {
			return tag, nil
		}
		if len(releases) < releasesPerPage || page >= maxReleasePages {
			return "", &manager.ErrVersionNotFound{Package: repo, Version: targetVersion}
		}
		releases = nil
		if err := GetClient().RESTRequest(ctx, "GET", fmt.Sprintf("%s&page=%d", endpoint, page+1), &releases); err != nil {
			return "", fmt.Errorf("failed to list releases: %w", err)
		}
	}
}

const (
	releasesPerPage = 100
	maxReleasePages = 10
)

// matchReleaseTag returns the tag of the release whose tag, normalized tag, or
// version_expr transformation equals targetVersion, or "" when none does.
func matchReleaseTag(releases []restRelease, targetVersion, versionExpr string, releaseFilters []string) string {
	logger.V(4).Infof("Trying exact tag match for: %s or v%s", targetVersion, targetVersion)
	for _, rel := range releases {
		if releaseMatchesFilters(rel, releaseFilters) && (rel.TagName == targetVersion || rel.TagName == "v"+targetVersion) {
			logger.V(3).Infof("Found exact tag match: %s", rel.TagName)
			return rel.TagName
		}
	}

	// Try version normalization match
	normalizedTarget := versionpkg.Normalize(targetVersion)
	for _, rel := range releases {
		if releaseMatchesFilters(rel, releaseFilters) && versionpkg.Normalize(rel.TagName) == normalizedTarget {
			return rel.TagName
		}
	}

	// If version_expr is provided, try applying it to each tag and see if it matches targetVersion
	if versionExpr != "" {
		logger.V(4).Infof("Trying version_expr match with expr: %s", versionExpr)
		for _, rel := range releases {
			if !releaseMatchesFilters(rel, releaseFilters) {
				continue
			}
			testVersion := types.Version{
				Tag:     rel.TagName,
				Version: versionpkg.Normalize(rel.TagName),
			}
			transformed, err := versionpkg.ApplyVersionExpr([]types.Version{testVersion}, versionExpr)
			if err != nil {
				logger.V(1).Infof("Failed to apply version_expr to tag %s: %v", rel.TagName, err)
				continue
			}

			if len(transformed) > 0 && (transformed[0].Version == targetVersion ||
				transformed[0].Version == normalizedTarget ||
				transformed[0].Tag == targetVersion) {
				logger.V(3).Infof("Found version_expr match: tag %s transformed to %s", rel.TagName, transformed[0].Version)
				return rel.TagName
			}
		}
	}

	return ""
}

// fetchAllReleaseAssets fetches all assets from a release using REST API
func fetchAllReleaseAssets(ctx context.Context, owner, repo, tagName string) ([]AssetInfo, error) {
	endpoint := fmt.Sprintf("/repos/%s/%s/releases/tags/%s", owner, repo, tagName)
	var release restRelease
	if err := GetClient().RESTRequest(ctx, "GET", endpoint, &release); err != nil {
		return nil, fmt.Errorf("failed to fetch release: %w", err)
	}

	assets := make([]AssetInfo, len(release.Assets))
	for i, a := range release.Assets {
		assets[i] = AssetInfo{
			Name:               a.Name,
			BrowserDownloadURL: a.BrowserDownloadURL,
			ID:                 a.ID,
			SHA256:             stripChecksumPrefix(a.Digest),
		}
	}
	return assets, nil
}

// resolveLatestWithIteration tries multiple releases to find one with matching assets
func (m *GitHubReleaseManager) resolveLatestWithIteration(ctx context.Context, pkg types.Package, plat platform.Platform) (*types.Resolution, error) {
	parts := strings.Split(pkg.Repo, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo format: %s", pkg.Repo)
	}

	iterator := &githubReleaseIterator{
		mgr:              m,
		pkg:              pkg,
		plat:             plat,
		owner:            parts[0],
		repo:             parts[1],
		requestedVersion: "latest",
	}
	return manager.IterateReleasesForAsset(ctx, iterator, manager.GetIterateVersions(ctx))
}

// resolveStableWithIteration tries stable releases to find one with matching assets
func (m *GitHubReleaseManager) resolveStableWithIteration(ctx context.Context, pkg types.Package, plat platform.Platform) (*types.Resolution, error) {
	parts := strings.Split(pkg.Repo, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo format: %s", pkg.Repo)
	}

	iterator := &githubReleaseIterator{
		mgr:              m,
		pkg:              pkg,
		plat:             plat,
		owner:            parts[0],
		repo:             parts[1],
		stableOnly:       true,
		requestedVersion: "stable",
	}
	// Default to trying 10 stable releases (no flag required for stable)
	return manager.IterateReleasesForAsset(ctx, iterator, 10)
}

// githubReleaseIterator implements manager.ReleaseIterator for GitHub releases
type githubReleaseIterator struct {
	mgr              *GitHubReleaseManager
	pkg              types.Package
	plat             platform.Platform
	owner            string
	repo             string
	stableOnly       bool   // filter out prereleases when true
	requestedVersion string // original version constraint (e.g., "latest", "stable")
}

// FetchReleases fetches recent releases from GitHub REST API
func (i *githubReleaseIterator) FetchReleases(ctx context.Context, limit int) ([]manager.ReleaseInfo, error) {
	fetchLimit := limit
	if len(manager.GetReleaseFilters(ctx)) > 0 {
		fetchLimit = 100
	} else if i.stableOnly {
		fetchLimit = limit * 2
	}

	endpoint := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", i.owner, i.repo, fetchLimit)
	var releases []restRelease
	if err := GetClient().RESTRequest(ctx, "GET", endpoint, &releases); err != nil {
		return nil, fmt.Errorf("failed to list releases: %w", err)
	}

	candidates := filterReleaseCandidates(releases, i.stableOnly, manager.GetReleaseFilters(ctx), limit)
	result := make([]manager.ReleaseInfo, 0, len(candidates))
	for _, rel := range candidates {
		result = append(result, manager.ReleaseInfo{
			Tag:          rel.TagName,
			Version:      versionpkg.Normalize(rel.TagName),
			PublishedAt:  rel.PublishedAt,
			IsPrerelease: isPrerelease(rel),
		})
	}
	return result, nil
}

// TryResolve attempts to resolve a specific release
func (i *githubReleaseIterator) TryResolve(ctx context.Context, release manager.ReleaseInfo) (*types.Resolution, error) {
	if i.pkg.URLTemplate != "" {
		return i.mgr.resolvePublishedTemplate(ctx, i.pkg, release.Tag, i.plat)
	}

	// Fetch the full release to get assets
	rel, err := i.mgr.fetchReleaseViaREST(ctx, i.owner, i.repo, "tags/"+release.Tag)
	if err != nil {
		return nil, err
	}

	resolution, buildErr := i.mgr.buildResolutionFromRelease(ctx, i.pkg, rel, i.plat)
	if buildErr != nil {
		return nil, buildErr
	}

	// Set version to the original constraint (e.g., "latest", "stable")
	if i.requestedVersion != "" {
		resolution.Version = i.requestedVersion
	}
	return resolution, nil
}

// Install downloads and installs the binary
func (m *GitHubReleaseManager) Install(ctx context.Context, resolution *types.Resolution, opts types.InstallOptions) error {
	return fmt.Errorf("install method not yet implemented - use existing Install")
}

// GetChecksums returns nil since GitHub release assets include SHA256 digest in REST API
func (m *GitHubReleaseManager) GetChecksums(ctx context.Context, pkg types.Package, version string) (map[string]string, error) {
	return nil, nil
}

// Verify checks if an installed binary matches expectations
func (m *GitHubReleaseManager) Verify(ctx context.Context, binaryPath string, pkg types.Package) (*types.InstalledInfo, error) {
	return nil, fmt.Errorf("verify not implemented yet")
}

// WhoAmI returns authentication status and user information for GitHub
func (m *GitHubReleaseManager) WhoAmI(ctx context.Context) *types.AuthStatus {
	client := GetClient().Client()
	status := &types.AuthStatus{
		Service:     "GitHub",
		TokenSource: GetClient().TokenSource(),
	}

	user, response, err := client.Users.Get(ctx, "")
	if err != nil {
		status.Authenticated = false
		status.Error = fmt.Sprintf("Failed to get user info: %v", err)
		status.HasPermissions = false

		if response != nil {
			status.RateLimit = extractRateLimit(response)
		}
		return status
	}

	status.Authenticated = true
	status.HasPermissions = true

	if user != nil {
		userInfo := &types.UserInfo{
			Username: user.GetLogin(),
			Name:     user.GetName(),
			Email:    user.GetEmail(),
			Company:  user.GetCompany(),
		}

		if createdAt := user.GetCreatedAt(); !createdAt.IsZero() {
			userInfo.CreatedAt = &createdAt.Time
		}

		status.User = userInfo
	}

	if response != nil {
		status.RateLimit = extractRateLimit(response)
	}

	return status
}

// extractRateLimit extracts rate limit information from GitHub API response
func extractRateLimit(response *github.Response) *types.RateLimit {
	if response == nil || response.Rate.Limit == 0 {
		return nil
	}

	resetTime := response.Rate.Reset.Time
	return &types.RateLimit{
		Remaining: response.Rate.Remaining,
		Total:     response.Rate.Limit,
		ResetTime: &resetTime,
	}
}

// isRateLimitError checks if an error is a GitHub rate limit error
func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}

	var rateLimitErr *github.RateLimitError
	if errors.As(err, &rateLimitErr) {
		return true
	}

	var abuseErr *github.AbuseRateLimitError
	if errors.As(err, &abuseErr) {
		return true
	}

	errMsg := err.Error()
	return strings.Contains(errMsg, "API rate limit exceeded") ||
		strings.Contains(errMsg, "403 Forbidden") ||
		strings.Contains(errMsg, "rate limit") ||
		strings.Contains(errMsg, "forbidden (remaining=")
}

// handleRateLimitFallback handles rate limit errors by using fallback version
// If strict checksum mode is enabled, it returns the error. Otherwise, it builds
// a resolution without checksum using the fallback version and url_template or asset_patterns.
func (m *GitHubReleaseManager) handleRateLimitFallback(ctx context.Context, pkg types.Package, version string, plat platform.Platform, originalErr error) (*types.Resolution, error) {
	// Strict mode needs a checksum; a checksum_file provides one off-API, so only bail
	// when there's no checksum_file.
	if manager.GetStrictChecksum(ctx) && pkg.ChecksumFile == "" {
		return nil, fmt.Errorf("rate limited and --strict-checksum requires checksum verification: %w", originalErr)
	}

	// Determine fallback version
	fallbackVersion := pkg.FallbackVersion
	if fallbackVersion == "" {
		fallbackVersion = "latest"
	}

	// Check if we have url_template or non-wildcard asset_patterns to build a fallback URL
	hasURLTemplate := pkg.URLTemplate != ""
	hasAssetPattern := m.hasNonWildcardAssetPattern(pkg, plat)

	if !hasURLTemplate && !hasAssetPattern {
		return nil, fmt.Errorf("rate limited and no url_template or asset_patterns configured for fallback: %w", originalErr)
	}

	if pkg.ChecksumFile != "" {
		logger.Warnf("GitHub rate limited, using fallback version '%s' (checksum verified via checksum_file)", fallbackVersion)
	} else {
		logger.Warnf("GitHub rate limited, using fallback version '%s' without checksum verification", fallbackVersion)
	}

	// Use the requested version for templating if it looks like a specific version. "stable" is
	// the newest release that isn't a prerelease, which is what GitHub's latest release is.
	versionForTemplate := version
	if version == "latest" || version == "stable" || version == "" {
		versionForTemplate = fallbackVersion
	}

	var resolution *types.Resolution
	var err error
	if versionForTemplate == "latest" || versionForTemplate == "" {
		// No concrete version to template; resolve the real tag via redirect rather than
		// building a bogus "vlatest" URL.
		parts := strings.Split(pkg.Repo, "/")
		if len(parts) != 2 {
			return nil, fmt.Errorf("rate limited and could not resolve a concrete version for fallback: %w", originalErr)
		}
		tag, tagErr := ResolveLatestTagViaRedirect(ctx, parts[0], parts[1])
		if tagErr != nil {
			return nil, fmt.Errorf("rate limited and could not resolve a concrete version for fallback: %w", originalErr)
		}
		resolution, err = m.buildDeterministicResolution(pkg, versionpkg.Normalize(tag), tag, plat)
	} else {
		resolution, err = m.buildFallbackResolution(pkg, versionForTemplate, plat)
	}
	if err != nil {
		return nil, err
	}

	// checksum_file may fail to resolve a URL (e.g. template/CEL error); strict mode must
	// still end up with a real checksum source rather than silently skipping verification.
	if manager.GetStrictChecksum(ctx) && resolution.ChecksumURL == "" && resolution.Checksum == "" {
		return nil, fmt.Errorf("rate limited and --strict-checksum requires checksum verification: %w", originalErr)
	}

	return resolution, nil
}

// hasNonWildcardAssetPattern checks if the package has an asset pattern for the platform
// that doesn't contain wildcards (can be used to construct a deterministic download URL)
func (m *GitHubReleaseManager) hasNonWildcardAssetPattern(pkg types.Package, plat platform.Platform) bool {
	if pkg.AssetPatterns == nil {
		return false
	}
	pattern, err := manager.ResolveAssetPattern(pkg.AssetPatterns, plat)
	if err != nil || pattern == "" {
		return false
	}
	// Check if pattern contains wildcards
	return !strings.Contains(pattern, "*") && !strings.Contains(pattern, "?")
}

// canResolveWithoutAPI reports whether a package can be resolved without the REST API:
// a non-wildcard asset pattern (for the URL) + a checksum_file, and no version transforms.
func (m *GitHubReleaseManager) canResolveWithoutAPI(pkg types.Package, plat platform.Platform) bool {
	return pkg.ChecksumFile != "" &&
		pkg.VersionExpr == "" &&
		pkg.VersionFallback == "" &&
		m.hasNonWildcardAssetPattern(pkg, plat)
}

// resolveWithoutAPI resolves a version with no REST API call: the tag comes from the
// releases/latest redirect (latest) or the version itself (pinned). Errors back to the
// REST path for "stable" or when no checksum source results.
func (m *GitHubReleaseManager) resolveWithoutAPI(ctx context.Context, pkg types.Package, owner, repo, version string, plat platform.Platform) (*types.Resolution, error) {
	var resolution *types.Resolution
	var err error

	switch version {
	case "latest", "":
		tag, tagErr := ResolveLatestTagViaRedirect(ctx, owner, repo)
		if tagErr != nil {
			return nil, tagErr
		}
		logger.V(3).Infof("Resolved latest tag for %s/%s via redirect: %s (no API)", owner, repo, tag)
		resolution, err = m.buildDeterministicResolution(pkg, versionpkg.Normalize(tag), tag, plat)
	case "stable":
		// "stable" needs the release list to pick the first non-prerelease; defer to REST.
		return nil, fmt.Errorf("no-API path does not support %q", version)
	default:
		tag, tagErr := ResolvePinnedTagViaRelease(ctx, owner, repo, version)
		if tagErr != nil {
			return nil, tagErr
		}
		resolution, err = m.buildDeterministicResolution(pkg, version, tag, plat)
	}

	if err != nil {
		return nil, err
	}
	if resolution.ChecksumURL == "" && resolution.Checksum == "" {
		return nil, fmt.Errorf("could not derive checksum source for %s from checksum_file", pkg.Name)
	}

	return resolution, nil
}

// buildChecksumURL turns pkg.ChecksumFile (a full URL, or a release asset name; comma-
// separated for multiple) into a comma-separated list of URLs.
func (m *GitHubReleaseManager) buildChecksumURL(pkg types.Package, assetName, version, tag string, plat platform.Platform) string {
	if pkg.ChecksumFile == "" {
		return ""
	}

	data := map[string]interface{}{
		"os":      plat.OS,
		"arch":    plat.Arch,
		"name":    pkg.Name,
		"version": depstemplate.NormalizeVersion(version),
		"tag":     tag,
		"asset":   assetName,
	}

	var urls []string
	for _, entry := range strings.Split(pkg.ChecksumFile, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		checksumFile, err := depstemplate.EvaluateCELOrTemplate(entry, data)
		if err != nil || checksumFile == "" {
			logger.V(4).Infof("Failed to evaluate checksum_file %q for %s: %v", entry, pkg.Name, err)
			return ""
		}
		if hasURLSchema(checksumFile) {
			// Already a full URL (e.g. external checksum host) - use as-is.
			urls = append(urls, checksumFile)
		} else {
			// Otherwise it is a release asset name - build the GitHub release download URL.
			urls = append(urls, fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", pkg.Repo, tag, checksumFile))
		}
	}

	return strings.Join(urls, ",")
}

// buildFallbackResolution resolves a pinned version, deriving the tag as "v"+version.
func (m *GitHubReleaseManager) buildFallbackResolution(pkg types.Package, version string, plat platform.Platform) (*types.Resolution, error) {
	tagName := version
	if !strings.HasPrefix(version, "v") {
		tagName = "v" + version
	}
	return m.buildDeterministicResolution(pkg, version, tagName, plat)
}

// buildDeterministicResolution builds a resolution from a known tag with no REST API call,
// wiring the checksum_file URL when configured.
func (m *GitHubReleaseManager) buildDeterministicResolution(pkg types.Package, version, tagName string, plat platform.Platform) (*types.Resolution, error) {
	// Get the asset pattern for this platform
	assetPattern, err := manager.ResolveAssetPattern(pkg.AssetPatterns, plat, pkg.Name)
	if err != nil {
		// If asset-patterns are defined but don't include this platform, return the error
		var platformErr *manager.ErrPlatformNotSupported
		if errors.As(err, &platformErr) && len(pkg.AssetPatterns) > 0 {
			return nil, err
		}
	}
	if assetPattern == "" {
		assetPattern = "{{.name}}-{{.os}}-{{.arch}}"
	}

	normalizedVersion := versionpkg.Normalize(version)

	// Template the asset pattern
	templatedPattern, err := m.templateString(assetPattern, map[string]string{
		"name": pkg.Name, "version": normalizedVersion, "tag": tagName,
		"os": plat.OS, "arch": plat.Arch,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to template asset pattern: %w", err)
	}

	var downloadURL string
	if pkg.URLTemplate != "" {
		// Use url_template if provided
		urlTemplate := manager.NormalizeURLTemplate(pkg.URLTemplate)
		downloadURL, err = m.templateString(urlTemplate, map[string]string{
			"name":    pkg.Name,
			"version": depstemplate.NormalizeVersion(version),
			"tag":     tagName,
			"os":      plat.OS,
			"arch":    plat.Arch,
			"asset":   templatedPattern,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to template URL: %w", err)
		}
	} else {
		// Build GitHub release download URL from repo and asset pattern
		downloadURL = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", pkg.Repo, tagName, templatedPattern)
	}

	resolution := &types.Resolution{
		Package:     pkg,
		Version:     version,
		Platform:    plat,
		DownloadURL: downloadURL,
		IsArchive:   isArchiveFile(downloadURL),
	}

	// Wire checksum_file -> ChecksumURL so verification works without the REST API digest.
	if pkg.ChecksumFile != "" {
		if checksumURL := m.buildChecksumURL(pkg, templatedPattern, normalizedVersion, tagName, plat); checksumURL != "" {
			resolution.ChecksumURL = checksumURL
		}
	}

	if resolution.IsArchive {
		resolution.BinaryPath = m.guessBinaryPath(pkg, templatedPattern, normalizedVersion, tagName, plat)
	}

	logger.Debugf("Resolved %s", resolution.Pretty().ANSI())
	return resolution, nil
}

// formatDuration formats a duration in a human-readable way
func formatDuration(d time.Duration) string {
	if d < 0 {
		return "expired"
	}

	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60

	if hours > 0 {
		return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
	} else if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

// enhanceErrorWithVersions enhances version not found errors with available version suggestions
func (m *GitHubReleaseManager) enhanceErrorWithVersions(ctx context.Context, pkg types.Package, requestedVersion string, plat platform.Platform, originalErr error) error {
	versions, err := m.DiscoverVersions(ctx, pkg, plat, 20)
	if err != nil {
		return originalErr
	}
	return manager.EnhanceErrorWithVersions(pkg.Name, requestedVersion, versions, originalErr)
}

func (m *GitHubReleaseManager) guessBinaryPath(pkg types.Package, assetName, version, tagName string, plat platform.Platform) string {
	if pkg.BinaryPath != "" {
		data := map[string]any{
			"os":      plat.OS,
			"arch":    plat.Arch,
			"name":    pkg.Name,
			"version": version,
			"tag":     tagName,
			"asset":   assetName,
		}

		result, err := depstemplate.EvaluateCELOrTemplate(pkg.BinaryPath, data)
		if err == nil && result != "" {
			return result
		}
		return pkg.BinaryPath
	}

	if pkg.BinaryName != "" {
		return pkg.BinaryName
	}

	baseName := pkg.Name
	if plat.IsWindows() {
		baseName += ".exe"
	}

	return baseName
}

func (m *GitHubReleaseManager) templateString(pattern string, data map[string]string) (string, error) {
	return depstemplate.TemplateString(pattern, data)
}

// stripChecksumPrefix removes the checksum type prefix (e.g., "sha256:") from a digest string
func stripChecksumPrefix(digest string) string {
	if digest == "" {
		return ""
	}
	value, _ := checksum.ParseChecksum(digest)
	return value
}

// isArchiveFile returns true if the filename appears to be an archive
func isArchiveFile(filename string) bool {
	return manager.IsCompressedAsset(filename)
}

// hasURLSchema returns true if the string appears to be a URL with schema
func hasURLSchema(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

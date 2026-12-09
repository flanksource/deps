package webassets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

func (c assetCheckout) upstreamRelease(ctx context.Context, remote string, local []string) (Release, error) {
	out, err := toolOutput(ctx, "git", nil, c.root, "remote", "get-url", "--", remote)
	if err != nil {
		return Release{}, err
	}
	repository, err := githubRepoPath(string(out))
	if err != nil {
		return Release{}, err
	}
	refs, err := toolOutput(ctx, "git", nil, c.root, "ls-remote", "--refs", "--tags", "--", remote, "refs/tags/v*")
	if err != nil {
		return Release{}, err
	}
	var tags []string
	for _, line := range strings.Split(string(refs), "\n") {
		_, ref, _ := strings.Cut(line, "\t")
		tag, ok := strings.CutPrefix(ref, "refs/tags/")
		if ok && !slices.Contains(local, tag) {
			tags = append(tags, tag)
		}
	}
	return c.latest(ctx, tags, assetManifestSource{
		skipMissingSource: true,
		read: func(ctx context.Context, tag string) ([]byte, error) {
			address := url.URL{
				Scheme: "https", Host: "raw.githubusercontent.com",
				Path: "/" + repository + "/refs/tags/" + tag + "/" + c.manifest,
			}
			return readUpstreamManifest(ctx, address.String())
		},
	})
}

func githubRepoPath(remote string) (string, error) {
	remote = strings.TrimSpace(remote)
	if path, ok := strings.CutPrefix(remote, "git@github.com:"); ok {
		remote = "https://github.com/" + path
	}
	parsed, err := url.Parse(remote)
	if err != nil || parsed.Hostname() != "github.com" {
		return "", fmt.Errorf("the asset discovery remote must reference a public GitHub repository")
	}
	repository := strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")
	owner, repo, _ := strings.Cut(repository, "/")
	if owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", fmt.Errorf("the asset discovery remote must name a GitHub owner and repository")
	}
	return repository, nil
}

func readUpstreamManifest(ctx context.Context, address string) (data []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch web asset manifest %s: %w", address, err)
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch web asset manifest %s: HTTP %s", address, response.Status)
	}
	const maxManifestSize = 1 << 20
	data, err = io.ReadAll(io.LimitReader(response.Body, maxManifestSize+1))
	if err != nil {
		return nil, fmt.Errorf("read web asset manifest %s: %w", address, err)
	}
	if len(data) > maxManifestSize {
		return nil, fmt.Errorf("web asset manifest %s exceeds %d bytes", address, maxManifestSize)
	}
	return data, nil
}

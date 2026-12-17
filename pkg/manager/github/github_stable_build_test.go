package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("stable releases built by another project", func() {
	plat := platform.Platform{OS: "darwin", Arch: "arm64"}
	var published map[string]int
	var pkg types.Package

	BeforeEach(func() {
		published = map[string]int{}
		builds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Expect(r.Method).To(Equal(http.MethodHead))
			status, ok := published[r.URL.Path]
			if !ok {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
		}))
		DeferCleanup(builds.Close)
		pkg = types.Package{
			Name: "server", Repo: "acme/server",
			URLTemplate:     builds.URL + "/{{.version}}/{{.asset}}",
			AssetPatterns:   map[string]string{"*": "server-{{.os}}-{{.arch}}"},
			VersionFallback: `version.split(".")[0] + "." + version.split(".")[1] + ".0"`,
		}
		useGitHubRESTTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
				`[{"tag_name":"v1.38.0"},{"tag_name":"v1.38.0-rc.1","prerelease":true},{"tag_name":"v1.37.4"},{"tag_name":"v1.36.8"}]`,
			))}, nil
		})
	})

	It("uses the newest release while its build exists", func() {
		published["/1.38.0/server-darwin-arm64"] = http.StatusOK
		resolution, err := NewGitHubReleaseManager().resolveStableFromTemplate(context.Background(), pkg, "v1.38.0", plat)
		Expect(err).NotTo(HaveOccurred())
		Expect(resolution.Version).To(Equal("1.38.0"))
	})

	It("steps back to the newest release that has a build", func() {
		published["/1.37.0/server-darwin-arm64"] = http.StatusOK
		published["/1.36.0/server-darwin-arm64"] = http.StatusOK
		resolution, err := NewGitHubReleaseManager().resolveStableFromTemplate(context.Background(), pkg, "v1.38.0", plat)
		Expect(err).NotTo(HaveOccurred())
		Expect(resolution.Version).To(Equal("1.37.0"))
		Expect(resolution.DownloadURL).To(HaveSuffix("/1.37.0/server-darwin-arm64"))
	})

	It("keeps the newest release when the server fails rather than lacks the build", func() {
		published["/1.38.0/server-darwin-arm64"] = http.StatusServiceUnavailable
		resolution, err := NewGitHubReleaseManager().resolveStableFromTemplate(context.Background(), pkg, "v1.38.0", plat)
		Expect(err).NotTo(HaveOccurred())
		Expect(resolution.Version).To(Equal("1.38.0"))
	})

	It("reports every release it tried when none has a build", func() {
		_, err := NewGitHubReleaseManager().resolveStableFromTemplate(context.Background(), pkg, "v1.38.0", plat)
		Expect(manager.IsAssetNotFoundError(err)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("v1.38.0, v1.37.4, v1.36.8")))
	})
})

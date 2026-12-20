package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	configpkg "github.com/flanksource/deps/pkg/config"
	"github.com/flanksource/deps/pkg/manager"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Rate Limit Fallback", func() {
	var mgr *GitHubReleaseManager
	var ctx context.Context

	BeforeEach(func() {
		mgr = NewGitHubReleaseManager()
		ctx = context.Background()
	})

	Describe("handleRateLimitFallback", func() {
		var pkg types.Package
		var plat platform.Platform
		var rateLimitErr error

		BeforeEach(func() {
			pkg = types.Package{
				Name:        "test-tool",
				Repo:        "owner/test-tool",
				Manager:     "github_release",
				URLTemplate: "https://github.com/owner/test-tool/releases/download/{{.tag}}/{{.asset}}",
				AssetPatterns: map[string]string{
					"*": "{{.name}}-{{.os}}-{{.arch}}.tar.gz",
				},
			}
			plat = platform.Platform{OS: "linux", Arch: "amd64"}
			rateLimitErr = fmt.Errorf("API rate limit exceeded")
		})

		Context("with strict checksum enabled", func() {
			It("should return error when rate limited", func() {
				strictCtx := manager.WithStrictChecksum(ctx, true)
				resolution, err := mgr.handleRateLimitFallback(strictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("strict-checksum"))
				Expect(resolution).To(BeNil())
			})

			It("should fail when checksum_file is set but yields no checksum URL", func() {
				pkg.URLTemplate = ""
				pkg.AssetPatterns = map[string]string{"linux-amd64": "test-tool_{{.tag}}_linux_amd64.tar.gz"}
				pkg.ChecksumFile = `{{ "" }}` // evaluates to empty -> no checksum URL
				strictCtx := manager.WithStrictChecksum(ctx, true)
				resolution, err := mgr.handleRateLimitFallback(strictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("strict-checksum"))
				Expect(resolution).To(BeNil())
			})
		})

		Context("with strict checksum disabled", func() {
			It("should build fallback resolution with default version when url_template is configured", func() {
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution).ToNot(BeNil())
				Expect(resolution.Version).To(Equal("1.0.0"))
				Expect(resolution.DownloadURL).To(ContainSubstring("v1.0.0"))
				Expect(resolution.Checksum).To(BeEmpty())
			})

			It("should use fallback_version when specified", func() {
				pkg.FallbackVersion = "0.9.0"
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "latest", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution).ToNot(BeNil())
				Expect(resolution.Version).To(Equal("0.9.0"))
			})

			It("should template the latest release's tag, not the word, when 'stable' is requested", func() {
				previous := gitRefsHTTPClient
				DeferCleanup(func() { gitRefsHTTPClient = previous })
				gitRefsHTTPClient = func() *http.Client {
					return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						Expect(req.URL.String()).To(Equal("https://github.com/owner/test-tool/releases/latest"))
						header := http.Header{"Location": []string{"https://github.com/owner/test-tool/releases/tag/v2.3.4"}}
						return &http.Response{StatusCode: http.StatusFound, Body: io.NopCloser(strings.NewReader("")), Header: header}, nil
					})}
				}

				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "stable", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution.Version).To(Equal("2.3.4"))
				Expect(resolution.DownloadURL).To(Equal("https://github.com/owner/test-tool/releases/download/v2.3.4/test-tool-linux-amd64.tar.gz"))
			})

			It("should work with asset_patterns when url_template is not configured", func() {
				pkg.URLTemplate = ""
				pkg.AssetPatterns = map[string]string{
					"linux-amd64": "test-tool-linux-amd64.tar.gz",
				}
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution).ToNot(BeNil())
				Expect(resolution.DownloadURL).To(Equal("https://github.com/owner/test-tool/releases/download/v1.0.0/test-tool-linux-amd64.tar.gz"))
				Expect(resolution.Checksum).To(BeEmpty())
			})

			It("should honor strict checksum via checksum_file without the REST API", func() {
				pkg.URLTemplate = ""
				pkg.AssetPatterns = map[string]string{
					"linux-amd64": "test-tool_{{.tag}}_linux_amd64.tar.gz",
				}
				pkg.ChecksumFile = "{{.tag}}_checksums.txt"
				strictCtx := manager.WithStrictChecksum(ctx, true)
				resolution, err := mgr.handleRateLimitFallback(strictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution).ToNot(BeNil())
				Expect(resolution.DownloadURL).To(Equal("https://github.com/owner/test-tool/releases/download/v1.0.0/test-tool_v1.0.0_linux_amd64.tar.gz"))
				Expect(resolution.ChecksumURL).To(Equal("https://github.com/owner/test-tool/releases/download/v1.0.0/v1.0.0_checksums.txt"))
			})

			It("should fail when no url_template and no asset_patterns configured", func() {
				pkg.URLTemplate = ""
				pkg.AssetPatterns = nil
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("url_template or asset_patterns"))
				Expect(resolution).To(BeNil())
			})

			It("should fail when asset_pattern contains wildcards", func() {
				pkg.URLTemplate = ""
				pkg.AssetPatterns = map[string]string{
					"*": "test-tool-*-{{.os}}-{{.arch}}.tar.gz",
				}
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("url_template or asset_patterns"))
				Expect(resolution).To(BeNil())
			})
		})
	})

	Describe("buildFallbackResolution", func() {
		It("should build correct download URL", func() {
			pkg := types.Package{
				Name:        "kubectl",
				Repo:        "kubernetes/kubernetes",
				URLTemplate: "https://dl.k8s.io/release/{{.tag}}/bin/{{.os}}/{{.arch}}/kubectl",
			}
			plat := platform.Platform{OS: "linux", Arch: "amd64"}

			resolution, err := mgr.buildFallbackResolution(pkg, "1.28.0", plat)
			Expect(err).ToNot(HaveOccurred())
			Expect(resolution.DownloadURL).To(Equal("https://dl.k8s.io/release/v1.28.0/bin/linux/amd64/kubectl"))
			Expect(resolution.Checksum).To(BeEmpty())
			Expect(resolution.IsArchive).To(BeFalse())
		})

		It("should detect archives and set binary path", func() {
			pkg := types.Package{
				Name:        "helm",
				Repo:        "helm/helm",
				URLTemplate: "https://get.helm.sh/helm-{{.tag}}-{{.os}}-{{.arch}}.tar.gz",
			}
			plat := platform.Platform{OS: "darwin", Arch: "arm64"}

			resolution, err := mgr.buildFallbackResolution(pkg, "3.14.0", plat)
			Expect(err).ToNot(HaveOccurred())
			Expect(resolution.IsArchive).To(BeTrue())
			Expect(resolution.BinaryPath).ToNot(BeEmpty())
		})
	})

	Describe("buildChecksumURL", func() {
		plat := platform.Platform{OS: "linux", Arch: "amd64"}

		It("builds a release download URL from a checksum_file asset name", func() {
			pkg := types.Package{Name: "postgres", Repo: "flanksource/mission-control-plugins", ChecksumFile: "{{.tag}}_checksums.txt"}
			Expect(mgr.buildChecksumURL(pkg, "postgres_v1.7.1_linux_amd64.tar.gz", "1.7.1", "v1.7.1", plat)).
				To(Equal("https://github.com/flanksource/mission-control-plugins/releases/download/v1.7.1/v1.7.1_checksums.txt"))
		})

		It("builds a comma-separated list for multiple checksum files", func() {
			pkg := types.Package{Name: "tool", Repo: "o/r", ChecksumFile: "{{.tag}}_checksums.txt, {{.tag}}_sha512.txt"}
			Expect(mgr.buildChecksumURL(pkg, "tool_linux_amd64.tar.gz", "1.0.0", "v1.0.0", plat)).
				To(Equal("https://github.com/o/r/releases/download/v1.0.0/v1.0.0_checksums.txt,https://github.com/o/r/releases/download/v1.0.0/v1.0.0_sha512.txt"))
		})

		It("uses a full checksum URL as-is", func() {
			pkg := types.Package{Name: "tool", Repo: "o/r", ChecksumFile: "https://example.com/{{.tag}}/checksums.txt"}
			Expect(mgr.buildChecksumURL(pkg, "tool.tar.gz", "1.0.0", "v1.0.0", plat)).
				To(Equal("https://example.com/v1.0.0/checksums.txt"))
		})
	})

	Describe("canResolveWithoutAPI", func() {
		plat := platform.Platform{OS: "linux", Arch: "amd64"}

		It("should be true for deterministic asset_patterns with a checksum_file", func() {
			pkg := types.Package{
				Name:          "postgres",
				Repo:          "flanksource/mission-control-plugins",
				ChecksumFile:  "{{.tag}}_checksums.txt",
				AssetPatterns: map[string]string{"linux-amd64": "postgres_{{.tag}}_linux_amd64.tar.gz"},
			}
			Expect(mgr.canResolveWithoutAPI(pkg, plat)).To(BeTrue())
		})

		It("should be false without a checksum_file", func() {
			pkg := types.Package{
				Name:          "postgres",
				Repo:          "flanksource/mission-control-plugins",
				AssetPatterns: map[string]string{"linux-amd64": "postgres_{{.tag}}_linux_amd64.tar.gz"},
			}
			Expect(mgr.canResolveWithoutAPI(pkg, plat)).To(BeFalse())
		})

		It("should be false for wildcard asset_patterns", func() {
			pkg := types.Package{
				Name:          "tool",
				Repo:          "owner/tool",
				ChecksumFile:  "{{.tag}}_checksums.txt",
				AssetPatterns: map[string]string{"*": "tool-*-{{.os}}-{{.arch}}.tar.gz"},
			}
			Expect(mgr.canResolveWithoutAPI(pkg, plat)).To(BeFalse())
		})

		It("should be false when version_expr is configured", func() {
			pkg := types.Package{
				Name:          "tool",
				Repo:          "owner/tool",
				ChecksumFile:  "{{.tag}}_checksums.txt",
				VersionExpr:   "version",
				AssetPatterns: map[string]string{"linux-amd64": "tool_{{.tag}}_linux_amd64.tar.gz"},
			}
			Expect(mgr.canResolveWithoutAPI(pkg, plat)).To(BeFalse())
		})
	})

	Describe("resolveWithoutAPI", func() {
		plat := platform.Platform{OS: "linux", Arch: "amd64"}
		pkg := types.Package{
			Name:          "postgres",
			Repo:          "flanksource/mission-control-plugins",
			ChecksumFile:  "{{.tag}}_checksums.txt",
			AssetPatterns: map[string]string{"linux-amd64": "postgres_{{.tag}}_linux_amd64.tar.gz"},
		}

		It("resolves a pinned version with no REST API call", func() {
			res, err := mgr.resolveWithoutAPI(ctx, pkg, "flanksource", "mission-control-plugins", "v1.7.1", plat)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.DownloadURL).To(Equal("https://github.com/flanksource/mission-control-plugins/releases/download/v1.7.1/postgres_v1.7.1_linux_amd64.tar.gz"))
			Expect(res.ChecksumURL).To(Equal("https://github.com/flanksource/mission-control-plugins/releases/download/v1.7.1/v1.7.1_checksums.txt"))
		})

		It("derives the v-prefixed tag for a bare pinned version", func() {
			res, err := mgr.resolveWithoutAPI(ctx, pkg, "flanksource", "mission-control-plugins", "1.7.1", plat)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.DownloadURL).To(ContainSubstring("/download/v1.7.1/postgres_v1.7.1_linux_amd64.tar.gz"))
		})

		It("uses the bare tag when the repository tags releases without a v prefix", func() {
			uv := types.Package{
				Name:          "uv",
				Repo:          "astral-sh/uv",
				ChecksumFile:  "{{.asset}}.sha256",
				AssetPatterns: map[string]string{"linux-amd64": "uv-x86_64-unknown-linux-gnu.tar.gz"},
			}
			res, err := mgr.resolveWithoutAPI(ctx, uv, "astral-sh", "uv", "0.11.26", plat)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.DownloadURL).To(Equal("https://github.com/astral-sh/uv/releases/download/0.11.26/uv-x86_64-unknown-linux-gnu.tar.gz"))
			Expect(res.ChecksumURL).To(Equal("https://github.com/astral-sh/uv/releases/download/0.11.26/uv-x86_64-unknown-linux-gnu.tar.gz.sha256"))
		})

		It("fails when neither the v-prefixed nor the bare tag is a release", func() {
			_, err := mgr.resolveWithoutAPI(ctx, pkg, "flanksource", "mission-control-plugins", "0.0.0-missing", plat)
			Expect(err).To(MatchError(ContainSubstring("v0.0.0-missing or 0.0.0-missing")))
		})

		It("defers 'stable' to the REST path", func() {
			_, err := mgr.resolveWithoutAPI(ctx, pkg, "flanksource", "mission-control-plugins", "stable", plat)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("embedded registry", func() {
		It("resolves controller-gen v0.19.0 to its published binary", func() {
			useGitHubRESTTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				Expect(req.URL.Path).To(Equal("/repos/kubernetes-sigs/controller-tools/releases/tags/v0.19.0"))
				body := `{"tag_name":"v0.19.0","assets":[{"name":"controller-gen-linux-amd64","browser_download_url":"https://github.com/kubernetes-sigs/controller-tools/releases/download/v0.19.0/controller-gen-linux-amd64","digest":"sha256:5df5d2cced0621d7d8d8040ef20482f5c6e2ced32f1b1ad825f1bdf52f433161"}]}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			}))

			cfg, err := configpkg.LoadDefaultConfig()
			Expect(err).NotTo(HaveOccurred())

			resolution, err := mgr.Resolve(ctx, cfg.Registry["controller-gen"], "v0.19.0", platform.Platform{OS: "linux", Arch: "amd64"})
			Expect(err).NotTo(HaveOccurred())
			Expect(resolution.DownloadURL).To(Equal("https://github.com/kubernetes-sigs/controller-tools/releases/download/v0.19.0/controller-gen-linux-amd64"))
			Expect(resolution.Checksum).To(Equal("sha256:5df5d2cced0621d7d8d8040ef20482f5c6e2ced32f1b1ad825f1bdf52f433161"))
		})
	})

	Describe("isRateLimitError", func() {
		It("should detect rate limit messages in error string", func() {
			Expect(isRateLimitError(fmt.Errorf("API rate limit exceeded"))).To(BeTrue())
			Expect(isRateLimitError(fmt.Errorf("403 Forbidden"))).To(BeTrue())
			Expect(isRateLimitError(fmt.Errorf("rate limit"))).To(BeTrue())
		})

		It("should return false for non-rate-limit errors", func() {
			Expect(isRateLimitError(fmt.Errorf("not found"))).To(BeFalse())
			Expect(isRateLimitError(fmt.Errorf("network error"))).To(BeFalse())
			Expect(isRateLimitError(nil)).To(BeFalse())
		})
	})

	Describe("manager.GetStrictChecksum", func() {
		It("should return true by default", func() {
			Expect(manager.GetStrictChecksum(ctx)).To(BeTrue())
		})

		It("should return the value set via WithStrictChecksum", func() {
			nonStrictCtx := manager.WithStrictChecksum(ctx, false)
			Expect(manager.GetStrictChecksum(nonStrictCtx)).To(BeFalse())

			strictCtx := manager.WithStrictChecksum(ctx, true)
			Expect(manager.GetStrictChecksum(strictCtx)).To(BeTrue())
		})
	})
})

var _ = Describe("GitHubTagsManager Rate Limit Fallback", func() {
	var mgr *GitHubTagsManager
	var ctx context.Context

	BeforeEach(func() {
		mgr = NewGitHubTagsManager()
		ctx = context.Background()
	})

	Describe("handleRateLimitFallback", func() {
		var pkg types.Package
		var plat platform.Platform
		var rateLimitErr error

		BeforeEach(func() {
			pkg = types.Package{
				Name:        "test-tool",
				Repo:        "owner/test-tool",
				Manager:     "github_tags",
				URLTemplate: "https://example.com/releases/{{.tag}}/{{.asset}}",
				AssetPatterns: map[string]string{
					"*": "{{.name}}-{{.os}}-{{.arch}}.tar.gz",
				},
			}
			plat = platform.Platform{OS: "linux", Arch: "amd64"}
			rateLimitErr = fmt.Errorf("API rate limit exceeded")
		})

		Context("with strict checksum enabled", func() {
			It("should return error when rate limited", func() {
				strictCtx := manager.WithStrictChecksum(ctx, true)
				resolution, err := mgr.handleRateLimitFallback(strictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("strict-checksum"))
				Expect(resolution).To(BeNil())
			})
		})

		Context("with strict checksum disabled", func() {
			It("should build fallback resolution", func() {
				nonStrictCtx := manager.WithStrictChecksum(ctx, false)
				resolution, err := mgr.handleRateLimitFallback(nonStrictCtx, pkg, "1.0.0", plat, rateLimitErr)
				Expect(err).ToNot(HaveOccurred())
				Expect(resolution).ToNot(BeNil())
				Expect(resolution.Version).To(Equal("1.0.0"))
				Expect(resolution.Checksum).To(BeEmpty())
			})
		})
	})
})

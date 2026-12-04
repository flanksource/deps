package npm

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	"github.com/flanksource/deps/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestNPM(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "npm manager")
}

var _ = Describe("npm registry resolution", func() {
	It("resolves the stable version and decodes the tarball integrity for download verification", func(ctx SpecContext) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/vitest":
				_, _ = io.WriteString(w, `{"versions":{"5.0.0":{},"5.2.0-beta.1":{},"5.1.2":{}}}`)
			case "/vitest/latest":
				_, _ = io.WriteString(w, `{"version":"5.1.2"}`)
			case "/vitest/5.1.2":
				_, _ = io.WriteString(w, `{"version":"5.1.2","dist":{"tarball":"https://registry.npmjs.org/vitest/-/vitest-5.1.2.tgz","integrity":"sha512-VIa2wXV208WraXUbzH+dQUrGcFpPuaiRA8HlhXS8R6/sy9cynw6OMqGj8fmAlH1hot7huTCtWUE14+FdXU3eLw=="}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		mgr := &Manager{client: server.Client(), registry: server.URL}
		pkg := types.Package{Name: "vitest", Mode: "directory"}
		plat := platform.Platform{OS: "linux", Arch: "amd64"}
		resolver := version.NewResolver(mgr)

		selected, err := resolver.ResolveConstraint(ctx, pkg, "latest", plat)
		Expect(err).NotTo(HaveOccurred())
		resolution, err := mgr.Resolve(ctx, pkg, selected.ResolvedString(), plat)
		Expect(err).NotTo(HaveOccurred())
		Expect(resolution).To(Equal(&types.Resolution{
			Package: pkg, Version: "5.1.2", Platform: plat, IsArchive: true,
			DownloadURL: "https://registry.npmjs.org/vitest/-/vitest-5.1.2.tgz",
			Checksum:    "sha512:5486b6c17576d3c5ab69751bcc7f9d414ac6705a4fb9a89103c1e58574bc47afeccbd7329f0e8e32a1a3f1f980947d61a2dee1b930ad594135e3e15d5d4dde2f",
		}))

		selected, err = resolver.ResolveConstraint(ctx, pkg, "^5.0.0", plat)
		Expect(err).NotTo(HaveOccurred())
		Expect(selected.ResolvedString()).To(Equal("5.1.2"))
	})

	It("reads the Node.js engine requirement a published version declares", func(ctx SpecContext) {
		const pnpmVersion, pnpmEngine = "11.22.0", ">=22.13"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/pnpm/" + pnpmVersion:
				_, _ = io.WriteString(w, `{"version":"`+pnpmVersion+`","engines":{"node":"`+pnpmEngine+`"}}`)
			case "/left-pad/1.3.0":
				_, _ = io.WriteString(w, `{"version":"1.3.0"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		mgr := &Manager{client: server.Client(), registry: server.URL}

		declared, err := mgr.NodeEngine(ctx, "pnpm", pnpmVersion)
		Expect(err).NotTo(HaveOccurred())
		undeclared, err := mgr.NodeEngine(ctx, "left-pad", "1.3.0")
		Expect(err).NotTo(HaveOccurred())
		_, missingErr := mgr.NodeEngine(ctx, "pnpm", "0.0.0")

		Expect([]any{declared, undeclared, missingErr}).To(Equal([]any{pnpmEngine, "", missingErr}))
		Expect(missingErr).To(MatchError(ContainSubstring("HTTP 404")))
	})
})

package npm

import (
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	"github.com/flanksource/deps/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("resolves npm versions within the catalog's compatibility filter",
	func(ctx SpecContext, requested string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/jscpd":
				_, _ = io.WriteString(w, `{"versions":{"4.0.0":{},"4.3.0":{},"5.4.3":{}}}`)
			case "/jscpd/latest":
				_, _ = io.WriteString(w, `{"version":"5.4.3"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		mgr := &Manager{client: server.Client(), registry: server.URL}
		pkg := types.Package{Name: "jscpd", VersionExpr: `version.startsWith("4.")`}
		selected, err := version.NewResolver(mgr).ResolveConstraint(ctx, pkg, requested, platform.Current())
		Expect(err).NotTo(HaveOccurred())
		Expect(selected.ResolvedString()).To(Equal("4.3.0"))
	},
	Entry("latest", "latest"),
	Entry("stable", "stable"),
)

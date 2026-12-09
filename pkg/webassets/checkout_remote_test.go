package webassets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Upstream manifest requests", func() {
	It("sets a finite deadline when the caller has none", func() {
		original := http.DefaultClient
		DeferCleanup(func() { http.DefaultClient = original })
		http.DefaultClient = &http.Client{Transport: manifestTransport(func(request *http.Request) (*http.Response, error) {
			_, bounded := request.Context().Deadline()
			Expect(bounded).To(BeTrue())
			return nil, context.DeadlineExceeded
		})}

		_, err := readUpstreamManifest(context.Background(), "https://example.test/manifest.json")
		Expect(err).To(MatchError(context.DeadlineExceeded))
	})

	DescribeTable("honors an earlier caller deadline while waiting for", func(ctx SpecContext, sendHeaders bool, operation string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if sendHeaders {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
			}
			select {
			case <-request.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		DeferCleanup(server.Close)
		deadline, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()

		_, err := readUpstreamManifest(deadline, server.URL)
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(err.Error()).To(ContainSubstring(operation + " web asset manifest"))
	},
		Entry("headers", false, "fetch"),
		Entry("the response body", true, "read"),
	)
})

type manifestTransport func(*http.Request) (*http.Response, error)

func (f manifestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

package webassets

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestWebAssets(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Web Assets")
}

var _ = Describe("Serve", func() {
	It("serves embedded assets, maps, and browser navigation", func() {
		handler, err := Serve(Package{}, Options{Embedded: fstest.MapFS{
			"index.html":        {Data: []byte("<main>Example app</main>")},
			"assets/app.js":     {Data: []byte("export default 42")},
			"assets/app.js.map": {Data: []byte(`{"version":3}`)},
		}})
		Expect(err).NotTo(HaveOccurred())
		for _, request := range []struct {
			path, accept string
			status       int
			body         string
		}{
			{"/", "text/html", http.StatusOK, "<main>Example app</main>"},
			{"/reports/weekly", "text/html", http.StatusOK, "<main>Example app</main>"},
			{"/assets/app.js", "*/*", http.StatusOK, "export default 42"},
			{"/assets/app.js.map", "*/*", http.StatusOK, `{"version":3}`},
			{"/assets/missing.js.map", "text/html", http.StatusNotFound, "404"},
			{"/api/missing", "application/json", http.StatusNotFound, "404"},
		} {
			req := httptest.NewRequest(http.MethodGet, request.path, nil)
			req.Header.Set("Accept", request.accept)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			Expect(response.Code).To(Equal(request.status), request.path)
			Expect(response.Body.String()).To(ContainSubstring(request.body), request.path)
		}
	})

	It("rejects an embedded filesystem without an entry point", func() {
		_, err := Serve(Package{}, Options{Embedded: fstest.MapFS{"app.js": {}}})
		Expect(err).To(MatchError(ContainSubstring("index.html")))
	})

	It("rejects a mutable release reference before preparing any tools", func() {
		_, err := Serve(Package{Name: "@example/site", Version: "latest"}, Options{})
		Expect(err).To(MatchError(ContainSubstring("exact version")))
	})
})

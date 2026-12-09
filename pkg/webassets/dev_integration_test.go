//go:build integration && (darwin || linux)

package webassets

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Vite development handler", func() {
	It("installs the workspace, proxies HMR and stops Vite on cancellation", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{
			"name": "example-web",
			"private": true,
			"packageManager": "pnpm@12.15.0",
			"devDependencies": {"vite": "8.3.5"}
		}`), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "index.html"), []byte("<main>Example app</main>"), 0o644)).To(Succeed())
		run, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		handler, err := Serve(Package{}, Options{Context: run, Dev: true, Directory: dir, Output: GinkgoWriter})
		Expect(err).NotTo(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)

		response, err := server.Client().Get(server.URL + "/@vite/client")
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		client, err := io.ReadAll(response.Body)
		Expect(response.Body.Close()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		token := regexp.MustCompile(`wsToken\s*=\s*"([^"]+)"`).FindSubmatch(client)
		Expect(token).To(HaveLen(2), "Vite client HMR token")
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/?token="+string(token[1]), nil)
		Expect(err).NotTo(HaveOccurred())
		request.Header.Set("Connection", "Upgrade")
		request.Header.Set("Upgrade", "websocket")
		request.Header.Set("Sec-WebSocket-Version", "13")
		var nonce [16]byte
		_, err = rand.Read(nonce[:])
		Expect(err).NotTo(HaveOccurred())
		request.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(nonce[:]))
		request.Header.Set("Sec-WebSocket-Protocol", "vite-hmr")
		response, err = server.Client().Do(request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusSwitchingProtocols))
		Expect(response.Body.Close()).To(Succeed())

		cancel()
		Eventually(func() int {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", strings.NewReader("")))
			return recorder.Code
		}).WithTimeout(5 * time.Second).Should(Equal(http.StatusBadGateway))
	}, SpecTimeout(90*time.Second))
})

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
	DescribeTable("retries an occupied port, proxies HMR and stops Vite on cancellation", func(ctx SpecContext, packageManager string) {
		dir := GinkgoT().TempDir()
		manifest := map[string]any{
			"name": "example-web", "private": true,
			"devDependencies": map[string]string{"vite": "8.3.5"},
		}
		if packageManager != "" {
			manifest["packageManager"] = packageManager
		}
		Expect(writeJSON(filepath.Join(dir, "package.json"), manifest)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "vite.config.mjs"), []byte(`
			import { existsSync, writeFileSync } from 'node:fs'
			import { createServer } from 'node:http'
			import { setTimeout } from 'node:timers/promises'
			export default {
				logLevel: 'silent',
				plugins: [{
					name: 'occupy-first-port',
					async configureServer({ config }) {
						if (existsSync('occupied-port')) return
						const server = createServer((_, response) => response.end('another server'))
						await new Promise((resolve, reject) => server.once('error', reject)
							.listen(config.server.port, '127.0.0.1', resolve))
						writeFileSync('occupied-port', String(server.address().port))
						await setTimeout(300)
					},
				}],
			}
		`), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "index.html"), []byte("<main>Example app</main>"), 0o644)).To(Succeed())
		run, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		handler, err := Serve(Package{}, Options{Context: run, Dev: true, Directory: dir, Output: GinkgoWriter})
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(dir, "occupied-port")).To(BeAnExistingFile())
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
	},
		Entry("with npm", "", SpecTimeout(90*time.Second)),
		Entry("with pnpm", "pnpm@12.15.0", SpecTimeout(90*time.Second)),
	)
})

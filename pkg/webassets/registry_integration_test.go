//go:build integration && (darwin || linux)

package webassets

import (
	"encoding/json"
	"encoding/pem"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/flanksource/deps/pkg/installer"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("npm web bundle round trip", func() {
	It("reopens local assets under a relocated pnpm store", func(ctx SpecContext) {
		const name = "@example/local-site"
		root := GinkgoT().TempDir()
		bundle := filepath.Join(root, "www", "dist")
		Expect(os.MkdirAll(bundle, 0o755)).To(Succeed())
		const page = "<main>Local build</main>"
		Expect(os.WriteFile(filepath.Join(bundle, "index.html"), []byte(page), 0o644)).To(Succeed())

		first, moved := filepath.Join(root, "first"), filepath.Join(root, "moved")
		GinkgoT().Setenv("pnpm_config_store_dir", filepath.Join(first, "store"))
		install := installer.DefaultOptions()
		install.TmpDir = root
		opts := Options{Context: ctx, Directory: bundle, Installer: install, Output: GinkgoWriter}
		pin, err := Cache(name, PublishOptions{Options: opts})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(bundle, "index.html"), []byte("<main>Edited local build</main>"), 0o644)).To(Succeed())
		edited, err := Cache(name, PublishOptions{Options: opts})
		Expect(err).NotTo(HaveOccurred())
		Expect(edited.Version).NotTo(Equal(pin.Version))
		Expect(os.RemoveAll(filepath.Dir(bundle))).To(Succeed())
		Expect(os.Rename(first, moved)).To(Succeed())
		GinkgoT().Setenv("pnpm_config_store_dir", filepath.Join(moved, "store"))

		opened, err := OpenLocal(pin, opts)
		Expect(err).NotTo(HaveOccurred())
		contents, err := fs.ReadFile(opened.Files, "index.html")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(contents)).To(Equal(page))
	})

	It("publishes, verifies, serves and reuses a scoped bundle with real npm and pnpm", func(ctx SpecContext) {
		const name = "@example/site"
		const token = "local-registry-test"
		root := GinkgoT().TempDir()
		bundle := filepath.Join(root, "bundle")
		Expect(os.Mkdir(bundle, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bundle, "index.html"), []byte("<main>Example app</main>"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bundle, "app.js.map"), []byte(`{"version":3}`), 0o644)).To(Succeed())

		registry := httptest.NewTLSServer(&testRegistry{name: name, token: token})
		DeferCleanup(registry.Close)
		cert := filepath.Join(root, "ca.pem")
		Expect(os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: registry.Certificate().Raw}), 0o644)).To(Succeed())
		GinkgoT().Setenv("NODE_EXTRA_CA_CERTS", cert)
		GinkgoT().Setenv("NODE_AUTH_TOKEN", token)
		GinkgoT().Setenv("pnpm_config_store_dir", filepath.Join(root, "store"))
		GinkgoT().Setenv("npm_config_cache", filepath.Join(root, "npm-cache"))

		install := installer.DefaultOptions()
		install.TmpDir = root
		opts := Options{Context: ctx, Directory: bundle, Installer: install, Output: GinkgoWriter}
		publishOpts := PublishOptions{Options: opts, Registry: registry.URL}
		pin, err := Publish(name, publishOpts)
		Expect(err).NotTo(HaveOccurred())
		retry, err := Publish(name, publishOpts)
		Expect(err).NotTo(HaveOccurred())
		Expect(retry).To(Equal(pin))

		tagged, err := Open(Package{Name: name, Registry: registry.URL}, Options{
			Context: ctx, Directory: bundle, Installer: install, Tag: "bundle",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(tagged.Pin.Integrity).To(Equal(pin.Integrity))
		Expect(tagged.Pin.Version).To(Equal(pin.Version))

		invalid := pin
		replacement := "A"
		if pin.Integrity[7] == 'A' {
			replacement = "B"
		}
		invalid.Integrity = pin.Integrity[:7] + replacement + pin.Integrity[8:]
		_, err = Serve(invalid, opts)
		Expect(err).To(MatchError(ContainSubstring("integrity mismatch")))

		checkout := newGitCheckout(ctx)
		source := checkoutGit(ctx, checkout, "rev-parse", "HEAD")
		release := recordAssetRelease(ctx, checkout, "v1.0.0", source, pin)
		checkoutOpts := opts
		checkoutOpts.Checkout = &CheckoutOptions{Directory: checkout, Revision: source, ManifestPath: testManifestPath}
		opened, err := Open(Package{}, checkoutOpts)
		Expect(err).NotTo(HaveOccurred())
		Expect(opened.Release).To(Equal(&release))

		handler, err := Serve(Package{}, checkoutOpts)
		Expect(err).NotTo(HaveOccurred())
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/app.js.map", nil))
		Expect(response.Body.String()).To(Equal(`{"version":3}`))

		original := pin
		original.Version = "0.0.0-local"
		recovery := opts
		recovery.RecoveryTag = "latest"
		GinkgoT().Setenv("pnpm_config_store_dir", filepath.Join(root, "replacement-store"))
		fetched, err := OpenLocal(original, recovery)
		Expect(err).NotTo(HaveOccurred())
		Expect(fetched.Pin).To(Equal(pin))

		registry.Close()
		GinkgoT().Setenv("NODE_AUTH_TOKEN", "")
		offline, err := OpenLocal(original, recovery)
		Expect(err).NotTo(HaveOccurred())
		Expect(offline.Pin).To(Equal(pin))
		handler, err = Serve(pin, opts)
		Expect(err).NotTo(HaveOccurred())
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		Expect(response.Body.String()).To(Equal("<main>Example app</main>"))
	})
})

type testRegistry struct {
	mu       sync.Mutex
	name     string
	token    string
	metadata json.RawMessage
	tarball  []byte
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.Header.Get("Authorization") != "Bearer "+r.token {
		http.Error(w, "missing registry token", http.StatusUnauthorized)
		return
	}
	switch {
	case req.Method == http.MethodPut && req.URL.Path == "/"+r.name:
		r.publish(w, req)
	case req.Method == http.MethodGet && req.URL.Path == "/"+r.name && len(r.metadata) > 0:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(r.metadata)
	case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, ".tgz") && len(r.tarball) > 0:
		_, _ = w.Write(r.tarball)
	default:
		http.NotFound(w, req)
	}
}

func (r *testRegistry) publish(w http.ResponseWriter, req *http.Request) {
	if len(r.metadata) > 0 {
		http.Error(w, "version already exists", http.StatusConflict)
		return
	}
	var manifest struct {
		Name        string                    `json:"name"`
		Tags        map[string]string         `json:"dist-tags"`
		Versions    map[string]map[string]any `json:"versions"`
		Attachments map[string]struct {
			Data []byte `json:"data"`
		} `json:"_attachments"`
	}
	if err := json.NewDecoder(req.Body).Decode(&manifest); err != nil || len(manifest.Attachments) != 1 || len(manifest.Versions) != 1 {
		http.Error(w, "invalid npm publish request", http.StatusBadRequest)
		return
	}
	for file, attachment := range manifest.Attachments {
		r.tarball = attachment.Data
		for _, version := range manifest.Versions {
			dist := version["dist"].(map[string]any)
			dist["tarball"] = "https://" + req.Host + "/" + r.name + "/-/" + file
		}
	}
	manifest.Tags["latest"] = manifest.Tags["bundle"]
	r.metadata, _ = json.Marshal(map[string]any{"name": manifest.Name, "dist-tags": manifest.Tags, "versions": manifest.Versions})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

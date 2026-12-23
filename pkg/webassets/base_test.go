package webassets

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("WEB_ASSETS_BASE", func() {
	var base string
	embedded := fstest.MapFS{"app.js": {Data: []byte("embedded")}}

	BeforeEach(func() {
		base = GinkgoT().TempDir()
		GinkgoT().Setenv(WebAssetsBaseEnv, filepath.Join(base, "{binary}", ".bin", "web-assets"))
	})

	writeBundle := func(binary string) {
		GinkgoHelper()
		dist := filepath.Join(base, binary, ".bin", "web-assets", "dist")
		Expect(os.MkdirAll(dist, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dist, "app.js"), []byte("local "+binary), 0o600)).To(Succeed())
	}

	It("serves the binary's local bundle ahead of every other source", func() {
		writeBundle("example-app")
		writeBundle("other-app")

		bundle, err := Open(Package{}, Options{Binary: "example-app", Embedded: embedded})
		Expect(err).NotTo(HaveOccurred())
		Expect(fs.ReadFile(bundle.Files, "app.js")).To(Equal([]byte("local example-app")))
		Expect(bundle.Pin).To(Equal(Package{}))
	})

	It("uses the binary's normal sources when the base holds no bundle for it", func() {
		writeBundle("other-app")

		bundle, err := Open(Package{}, Options{Binary: "example-app", Embedded: embedded})
		Expect(err).NotTo(HaveOccurred())
		Expect(fs.ReadFile(bundle.Files, "app.js")).To(Equal([]byte("embedded")))
	})

	It("ignores the local bundle when the pinned sources are required", func() {
		writeBundle("example-app")

		bundle, err := Open(Package{}, Options{Binary: "example-app", Embedded: embedded, Pinned: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(fs.ReadFile(bundle.Files, "app.js")).To(Equal([]byte("embedded")))
	})

	It("rejects a local bundle directory without its web root", func() {
		Expect(os.MkdirAll(filepath.Join(base, "example-app", ".bin", "web-assets"), 0o755)).To(Succeed())

		_, err := Open(Package{}, Options{Binary: "example-app", Embedded: embedded})
		Expect(err).To(MatchError(ContainSubstring("WEB_ASSETS_BASE")))
		Expect(err).To(MatchError(ContainSubstring("dist")))
	})

	It("reports an unreadable page before serving", func() {
		writeBundle("example-app")
		page := filepath.Join(base, "example-app", ".bin", "web-assets", "dist", "index.html")
		Expect(os.WriteFile(page, []byte("page"), 0o600)).To(Succeed())
		Expect(os.Chmod(page, 0)).To(Succeed())
		if file, err := os.Open(page); err == nil {
			Expect(file.Close()).To(Succeed())
			Skip("this user can read files without permission")
		}

		_, err := Serve(Package{}, Options{Binary: "example-app", Embedded: embedded})
		Expect(err).To(MatchError(fs.ErrPermission))
	})

	It("names the running executable when no binary is given", func() {
		executable := os.Args[0]
		DeferCleanup(func() { os.Args[0] = executable })
		os.Args[0] = filepath.Join("bin", "example-app.exe")
		Expect(webAssetsBaseBinary(Options{})).To(Equal("example-app"))
	})
})

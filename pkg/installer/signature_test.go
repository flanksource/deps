package installer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/types"
)

var _ = Describe("Signed downloads", func() {
	var dest, cacheDir string

	BeforeEach(func() {
		dest = filepath.Join(GinkgoT().TempDir(), "jdk.tar.gz")
		cacheDir = GinkgoT().TempDir()
	})

	download := func(signature http.HandlerFunc, opts ...InstallOption) error {
		mux := http.NewServeMux()
		mux.HandleFunc("/jdk.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not signed by Adoptium")) })
		mux.HandleFunc("/jdk.tar.gz.sig", signature)
		server := httptest.NewServer(mux)
		DeferCleanup(server.Close)

		inst := New(append([]InstallOption{WithCacheDir(cacheDir)}, opts...)...)
		resolution := &types.Resolution{Package: types.Package{Name: "openjdk", SignatureKey: "adoptium"}}
		return inst.downloadVerified(server.URL+"/jdk.tar.gz", dest, "", resolution, &task.Task{})
	}

	It("removes a file whose signature is not the publisher's", func() {
		err := download(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("junk")) })
		Expect(err).To(MatchError(ContainSubstring("signature verification failed for jdk.tar.gz")))
		Expect(dest).NotTo(BeAnExistingFile())
	})

	It("removes a file that has no signature", func() {
		err := download(http.NotFound)
		Expect(err).To(MatchError(ContainSubstring("404")))
		Expect(dest).NotTo(BeAnExistingFile())
	})

	It("keeps the installed file when the replacement is refused", func() {
		Expect(os.WriteFile(dest, []byte("installed"), 0o600)).To(Succeed())
		Expect(download(http.NotFound)).NotTo(Succeed())
		Expect(os.ReadFile(dest)).To(BeEquivalentTo("installed"))
		entries, err := os.ReadDir(filepath.Dir(dest))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
	})

	It("does not cache a refused file", func() {
		Expect(download(http.NotFound)).NotTo(Succeed())
		cached, err := filepath.Glob(filepath.Join(cacheDir, "*", "*"))
		Expect(err).NotTo(HaveOccurred())
		Expect(cached).To(BeEmpty())
	})

	DescribeTable("signatureURL", func(in, want string) {
		Expect(signatureURL(in)).To(Equal(want))
	},
		Entry("release asset", "https://example.com/jdk-21.0.5%2B11/jdk.tar.gz", "https://example.com/jdk-21.0.5%2B11/jdk.tar.gz.sig"),
		Entry("query and fragment", "https://example.com/jdk.tar.gz?token=abc#top", "https://example.com/jdk.tar.gz.sig?token=abc"),
	)

	It("keeps the file when verification is turned off", func() {
		err := download(http.NotFound, WithSkipChecksum(true))
		Expect(err).NotTo(HaveOccurred())
		_, statErr := os.Stat(dest)
		Expect(statErr).NotTo(HaveOccurred())
	})
})

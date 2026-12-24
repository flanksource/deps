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
	download := func(signature http.HandlerFunc, opts ...InstallOption) (string, error) {
		mux := http.NewServeMux()
		mux.HandleFunc("/jdk.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not signed by Adoptium")) })
		mux.HandleFunc("/jdk.tar.gz.sig", signature)
		server := httptest.NewServer(mux)
		DeferCleanup(server.Close)

		dest := filepath.Join(GinkgoT().TempDir(), "jdk.tar.gz")
		inst := New(append([]InstallOption{WithCacheDir("")}, opts...)...)
		resolution := &types.Resolution{Package: types.Package{Name: "openjdk", SignatureKey: "adoptium"}}
		return dest, inst.downloadVerified(server.URL+"/jdk.tar.gz", dest, "", resolution, &task.Task{})
	}

	It("removes a file whose signature is not the publisher's", func() {
		dest, err := download(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("junk")) })
		Expect(err).To(MatchError(ContainSubstring("signature verification failed for jdk.tar.gz")))
		Expect(dest).NotTo(BeAnExistingFile())
	})

	It("removes a file that has no signature", func() {
		dest, err := download(http.NotFound)
		Expect(err).To(MatchError(ContainSubstring("404")))
		Expect(dest).NotTo(BeAnExistingFile())
	})

	It("keeps the file when verification is turned off", func() {
		dest, err := download(http.NotFound, WithSkipChecksum(true))
		Expect(err).NotTo(HaveOccurred())
		_, statErr := os.Stat(dest)
		Expect(statErr).NotTo(HaveOccurred())
	})
})

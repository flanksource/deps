package installer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/platform"
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("directory mode with a bare binary asset", func() {
	// pnpm publishes a bare executable before v11 and an archive holding the
	// executable and its dist/ from v11, so one directory-mode entry covers both.
	It("installs the binary as the app directory's file and links it into the bin dir", func() {
		const version = "10.24.0"
		payload := []byte("#!/bin/sh\necho " + version + "\n")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		DeferCleanup(server.Close)

		root := GinkgoT().TempDir()
		binDir, appDir := filepath.Join(root, "bin"), filepath.Join(root, "apps")
		pkg := types.Package{
			Name: "tool", Repo: "owner/tool", Manager: "github_release", Mode: "directory", Symlinks: []string{"tool"},
			VersionCommand: `cd / && exec "$DEPS_VERSION_BINARY/tool" --version`, VersionRegex: `(\d+\.\d+\.\d+)`,
		}
		preview := &InstallPreview{
			EffectiveVersion: version,
			Resolution: &types.Resolution{
				Package: pkg, Version: version,
				Platform:    platform.Platform{OS: "linux", Arch: "amd64"},
				DownloadURL: server.URL + "/tool-linux-x64",
				GitHubAsset: &types.GitHubAsset{AssetName: "tool-linux-x64"},
			},
		}
		err := New(WithBinDir(binDir), WithAppDir(appDir), WithTmpDir(root), WithSkipChecksum(true)).
			executePackageInstallation(context.Background(), "tool", pkg, preview, nil, &task.Task{}, nil)
		Expect(err).NotTo(HaveOccurred())

		installed := filepath.Join(appDir, "tool", "tool")
		info, err := os.Stat(installed)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()&0o111).NotTo(BeZero(), "the installed binary must be executable")
		Expect(filepath.EvalSymlinks(filepath.Join(binDir, "tool"))).To(Equal(mustEval(installed)))
		Expect(filepath.Join(binDir, "tool-linux-x64")).NotTo(BeAnExistingFile())
	})
})

func mustEval(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	Expect(err).NotTo(HaveOccurred())
	return resolved
}

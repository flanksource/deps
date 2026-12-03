//go:build !windows

package version

import (
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("shell version checks", func() {
	It("can run the installed binary from a different working directory", func() {
		const installedVersion = "3.9.0"
		binary := filepath.Join(GinkgoT().TempDir(), "example cli")
		Expect(os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$PWD\" = / ] || exit 1\necho "+installedVersion+"\n"), 0755)).To(Succeed())
		cwd, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		relativeBinary, err := filepath.Rel(cwd, binary)
		Expect(err).NotTo(HaveOccurred())

		actual, _, err := GetInstalledVersion(&task.Task{}, relativeBinary, `cd / && exec "$DEPS_VERSION_BINARY" --version`, `(\d+\.\d+\.\d+)`)
		Expect(err).NotTo(HaveOccurred())
		Expect(actual).To(Equal(installedVersion))
	})
})

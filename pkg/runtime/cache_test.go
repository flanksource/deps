package runtime_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestRuntimeCache(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Runtime cache")
}

// This test binary imports the package, so running it with no tests shows what importing alone does.
var _ = DescribeTable("importing the package does not need its cache",
	func(environment func() []string) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
			return strings.HasPrefix(entry, "HOME=") || strings.HasPrefix(entry, "XDG_CACHE_HOME=")
		})
		cmd.Env = append(cmd.Env, environment()...)
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	},
	Entry("without a home directory", func() []string { return nil }),
	Entry("with a damaged cache file", func() []string {
		dir := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(dir, "deps"), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "deps", "runtimes.json"), []byte("{"), 0o644)).To(Succeed())
		return []string{"XDG_CACHE_HOME=" + dir}
	}),
)

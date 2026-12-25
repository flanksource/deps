package runtime_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/flanksource/deps"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
)

func TestRuntimeCache(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Runtime cache")
}

// TestUseCache runs only as a child of the specs below, because a process opens its cache once.
func TestUseCache(t *testing.T) {
	script := os.Getenv("RUNTIME_CACHE_TEST_SCRIPT")
	if script == "" {
		t.Skip("run by the runtime cache specs")
	}
	_, err := deps.RunPython(script, deps.RunOptions{})
	fmt.Printf("result: %v\n", err)
}

// runTest runs this test binary, which imports the package, without a home or cache directory.
func runTest(pattern string, env ...string) string {
	cmd := exec.Command(os.Args[0], "-test.v", "-test.run="+pattern)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "HOME=") || strings.HasPrefix(entry, "XDG_CACHE_HOME=")
	}), env...)
	output, err := cmd.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	return string(output)
}

func cacheHome(content string) string {
	dir := GinkgoT().TempDir()
	Expect(os.MkdirAll(filepath.Join(dir, "deps"), 0o755)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(dir, "deps", "runtimes.json"), []byte(content), 0o644)).To(Succeed())
	return "XDG_CACHE_HOME=" + dir
}

var _ = Describe("runtime cache", func() {
	It("is not needed to import the package", func() {
		runTest("^$")
		runTest("^$", cacheHome("{"))
	})

	DescribeTable("when a runtime is used",
		func(content string, want types.GomegaMatcher) {
			script := filepath.Join(GinkgoT().TempDir(), "script.py")
			Expect(os.WriteFile(script, []byte("print(1)"), 0o644)).To(Succeed())
			Expect(runTest("^TestUseCache$", "RUNTIME_CACHE_TEST_SCRIPT="+script, cacheHome(content))).To(want)
		},
		Entry("reports a damaged cache instead of installing the runtime", "{",
			And(ContainSubstring("open runtime cache"), Not(ContainSubstring("install")))),
		Entry("treats a null cache as empty", "null", ContainSubstring("result: <nil>")),
	)
})

package projectenv

import (
	"context"
	"os"
	"path/filepath"

	"github.com/flanksource/deps/pkg/installer"
	depsversion "github.com/flanksource/deps/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	systemGo    = "1.27.1"
	switchedGo  = "1.27.4"
	requiredGo  = ">=1.27.4"
	olderCached = "1.26.9"
)

func executable(path, script string) string {
	Expect(os.MkdirAll(filepath.Dir(path), 0755)).To(Succeed())
	Expect(os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0755)).To(Succeed())
	return path
}

func fakeGo(path, version string) string {
	return executable(path, "echo 'go version go"+version+" darwin/arm64'\n")
}

func newSetup(root, appDir string) *setup {
	p, err := readProject(root)
	Expect(err).NotTo(HaveOccurred())
	return &setup{
		Options: Options{Installer: installer.InstallOptions{AppDir: appDir}},
		project: p,
		result: Result{Tools: []Tool{}, Environment: Environment{
			Set: map[string]string{}, Unset: []string{}, PathPrepend: []string{},
		}},
	}
}

var _ = Describe("installGo", func() {
	var root, bin string
	BeforeEach(func() {
		root, bin = GinkgoT().TempDir(), GinkgoT().TempDir()
		fixture(root, "go.mod", "module example.com/app\n\ngo "+switchedGo+"\n")
		GinkgoT().Setenv("PATH", bin)
	})

	It("uses the installed go when GOTOOLCHAIN=auto switches it to the required version", func() {
		goPath := executable(filepath.Join(bin, "go"), `
if [ "$GOTOOLCHAIN" = auto ] && [ -f go.mod ]; then v=`+switchedGo+`; else v=`+systemGo+`; fi
echo "go version go$v darwin/arm64"
`)
		s := newSetup(root, GinkgoT().TempDir())
		Expect(s.installGo(context.Background())).To(Succeed())
		Expect(s.result.Tools).To(Equal([]Tool{{Name: "go", Version: switchedGo, Path: goPath}}))
		Expect(s.result.Environment.Set).To(HaveKeyWithValue("GOTOOLCHAIN", "auto"))
	})

	It("installs when the installed go cannot reach the required version", func() {
		fakeGo(filepath.Join(bin, "go"), systemGo)
		err := newSetup(root, GinkgoT().TempDir()).installGo(context.Background())
		Expect(err).To(MatchError(ContainSubstring("cannot install go without a deps registry")))
	})
})

var _ = Describe("versioned app dir installs", func() {
	It("names a tool's folder {appDir}/{name}{version}", func() {
		appDir := GinkgoT().TempDir()
		Expect(newSetup(GinkgoT().TempDir(), appDir).versionedDir("go", switchedGo)).To(Equal(filepath.Join(appDir, "go"+switchedGo)))
	})

	It("reuses the newest versioned install that satisfies the constraint", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		appDir := GinkgoT().TempDir()
		fakeGo(filepath.Join(appDir, "go"+olderCached, "bin", "go"), olderCached)
		want := fakeGo(filepath.Join(appDir, "go"+switchedGo, "bin", "go"), switchedGo)
		fakeGo(filepath.Join(appDir, "gopls", "bin", "go"), "9.9.9")
		constraint, err := depsversion.ParseConstraint(requiredGo)
		Expect(err).NotTo(HaveOccurred())
		s := newSetup(GinkgoT().TempDir(), appDir)
		tool, found, err := s.findTool(context.Background(), toolSpec{
			name: "go", registry: "go", binary: "go", pattern: goVersionOutput, args: []string{"version"},
		}, constraint)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(tool).To(Equal(Tool{Name: "go", Version: switchedGo, Path: want}))
	})
})

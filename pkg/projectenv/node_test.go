package projectenv

import (
	"context"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("installNode", func() {
	const (
		systemNode    = "16.20.1"
		cachedNode    = "22.13.1"
		pnpmVersion   = "11.22.0"
		pnpmNodeFloor = ">=22.13"
	)

	It("selects a Node.js the pinned package manager supports when the project declares none", func() {
		root, bin, appDir := GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
		fixture(root, "package.json", `{"name":"web","packageManager":"pnpm@`+pnpmVersion+`+sha512.abc"}`)
		GinkgoT().Setenv("PATH", bin)
		executable(filepath.Join(bin, "node"), "echo v"+systemNode+"\n")
		pnpm := executable(filepath.Join(bin, "pnpm"), "echo "+pnpmVersion+"\n")
		node := executable(filepath.Join(appDir, "node"+cachedNode, "bin", "node"), "echo v"+cachedNode+"\n")

		var lookups []string
		install := func() []Tool {
			s := newSetup(root, appDir)
			s.nodeEngine = func(_ context.Context, name, version string) (string, error) {
				lookups = append(lookups, name+"@"+version)
				return pnpmNodeFloor, nil
			}
			Expect(s.installNode(context.Background())).To(Succeed())
			return s.result.Tools
		}

		first, second := install(), install()
		Expect([]any{first, second, lookups}).To(Equal([]any{
			[]Tool{{Name: "node", Version: cachedNode, Path: node}, {Name: "pnpm", Version: pnpmVersion, Path: pnpm}},
			[]Tool{{Name: "node", Version: cachedNode, Path: node}, {Name: "pnpm", Version: pnpmVersion, Path: pnpm}},
			[]string{"pnpm@" + pnpmVersion},
		}))
	})
})

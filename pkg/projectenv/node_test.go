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

	DescribeTable("resolves Node for a pnpm lockfile without a packageManager pin",
		func(pin, engine, expected string) {
			root, bin, appDir := GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
			fixture(root, "package.json", "{}")
			fixture(root, "pnpm-lock.yaml", "lockfileVersion: '9.0'")
			if pin != "" {
				fixture(root, ".node-version", pin)
			}
			GinkgoT().Setenv("PATH", bin)
			executable(filepath.Join(bin, "node"), "echo v"+systemNode+"\n")
			executable(filepath.Join(bin, "pnpm"), "echo "+pnpmVersion+"\n")
			for _, v := range []string{"24.23.0", "26.14.0"} {
				executable(filepath.Join(appDir, "node"+v, "bin", "node"), "echo v"+v+"\n")
			}
			s := newSetup(root, appDir)
			s.nodeEngine = func(_ context.Context, name, version string) (string, error) {
				Expect(name + "@" + version).To(Equal("pnpm@" + pnpmVersion))
				return engine, nil
			}
			Expect(s.installNode(context.Background())).To(Succeed())
			Expect(s.result.Tools[0].Version).To(Equal(expected))
		},
		Entry("rejects obsolete PATH Node even with no engine requirement", "", "", "26.14.0"),
		Entry("honors the resolved pnpm engine", "", ">=22 <26", "24.23.0"),
		Entry("keeps an explicit compatible pin", "16", ">=16", systemNode),
	)

	Describe("finding an unpinned pnpm", func() {
		const node24 = "24.23.0"
		var bin, appDir, node string
		var s *setup
		BeforeEach(func() {
			root := GinkgoT().TempDir()
			bin, appDir = GinkgoT().TempDir(), GinkgoT().TempDir()
			fixture(root, "package.json", "{}")
			fixture(root, "pnpm-lock.yaml", "lockfileVersion: '9.0'")
			GinkgoT().Setenv("PATH", bin)
			node = executable(filepath.Join(appDir, "node"+node24, "bin", "node"), "echo v"+node24+"\n")
			s = newSetup(root, appDir)
			s.nodeEngine = func(context.Context, string, string) (string, error) { return pnpmNodeFloor, nil }
		})

		It("runs a pnpm launcher on PATH with an installed Node", func() {
			pnpm := executable(filepath.Join(bin, "pnpm"), "node --version >/dev/null || exit 1\necho "+pnpmVersion+"\n")
			Expect(s.installNode(context.Background())).To(Succeed())
			Expect(s.result.Tools).To(Equal([]Tool{{Name: "node", Version: node24, Path: node}, {Name: "pnpm", Version: pnpmVersion, Path: pnpm}}))
		})

		It("reports the pnpm later commands run when the selected Node brings its own", func() {
			const bundledPnpm = "11.20.0"
			executable(filepath.Join(bin, "pnpm"), "echo "+pnpmVersion+"\n")
			bundled := executable(filepath.Join(filepath.Dir(node), "pnpm"), "echo "+bundledPnpm+"\n")
			Expect(s.installNode(context.Background())).To(Succeed())
			Expect(s.result.Tools).To(Equal([]Tool{{Name: "node", Version: node24, Path: node}, {Name: "pnpm", Version: bundledPnpm, Path: bundled}}))
			Expect(s.result.Environment.PathPrepend[0]).To(Equal(filepath.Dir(bundled)))
		})
	})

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

	It("keeps the first pnpm on PATH when a later member pins another version, installing that member with its own", func() {
		const memberPnpm = "12.15.0"
		root, member, appDir := GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
		fixture(root, "package.json", `{"name":"app","packageManager":"pnpm@`+pnpmVersion+`"}`)
		fixture(member, "package.json", `{"name":"docs","packageManager":"pnpm@`+memberPnpm+`"}`)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		node := executable(filepath.Join(appDir, "node"+cachedNode, "bin", "node"), "echo v"+cachedNode+"\n")
		rootPnpm := executable(filepath.Join(appDir, "pnpm"+pnpmVersion, "bin", "pnpm"), "echo "+pnpmVersion+"\n")
		otherPnpm := executable(filepath.Join(appDir, "pnpm"+memberPnpm, "bin", "pnpm"), "echo "+memberPnpm+"\n")

		s := newSetup(root, appDir)
		s.nodeEngine = func(context.Context, string, string) (string, error) { return pnpmNodeFloor, nil }
		Expect(s.installNode(context.Background())).To(Succeed())
		s.project = newSetup(member, appDir).project
		Expect(s.installNode(context.Background())).To(Succeed())

		Expect([]any{s.result.Tools, s.result.Environment.PathPrepend[:2]}).To(Equal([]any{
			[]Tool{
				{Name: "node", Version: cachedNode, Path: node},
				{Name: "pnpm", Version: pnpmVersion, Path: rootPnpm},
				{Name: "pnpm", Version: memberPnpm, Path: otherPnpm},
			},
			[]string{filepath.Dir(node), filepath.Dir(rootPnpm)},
		}))
	})
})

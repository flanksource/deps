package projectenv

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/flanksource/deps/pkg/installer"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestProjectEnv(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Project environment")
}

func fixture(root, name, contents string) string {
	path := filepath.Join(root, name)
	Expect(os.MkdirAll(filepath.Dir(path), 0755)).To(Succeed())
	Expect(os.WriteFile(path, []byte(contents), 0644)).To(Succeed())
	return path
}

var _ = Describe("project environment discovery", func() {
	It("selects a package's declared workspace without including an independent project", func() {
		root := GinkgoT().TempDir()
		fixture(root, ".git", "gitdir: elsewhere")
		fixture(root, "package.json", `{"workspaces":["packages/*"]}`)
		member := fixture(root, "packages/web/package.json", `{"name":"web"}`)
		separate := fixture(root, "scripts/package.json", `{"name":"independent"}`)

		project, err := discover(filepath.Dir(member))
		Expect(err).NotTo(HaveOccurred())
		Expect(project.root).To(Equal(root))
		project, err = discover(filepath.Dir(separate))
		Expect(err).NotTo(HaveOccurred())
		Expect(project.root).To(Equal(filepath.Dir(separate)))
	})

	It("finds pnpm workspace packages outside the project directory, as pnpm does, and skips patterns matching none", func() {
		root := GinkgoT().TempDir()
		app := filepath.Join(root, "app", "ui")
		fixture(app, "package.json", `{"name":"app"}`)
		fixture(app, "pnpm-workspace.yaml", "packages:\n  - \".\"\n  - \"../../shared/*\"\n  - \"../../absent/pkg\"\n")
		fixture(root, "shared/kit/package.json", `{"name":"kit"}`)
		fixture(root, "shared/notes/README.md", "not a package")

		members, err := nodeWorkspaces(app, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(members).To(Equal([]string{filepath.Join(root, "shared", "kit")}))
	})

	It("keeps installed toolchains ahead of a system directory a tool was found in, which can hold older copies of them", func() {
		appDir := "/cache/deps/opt"
		s := &setup{Options: Options{Installer: installer.InstallOptions{AppDir: appDir}}, result: Result{Environment: Environment{PathPrepend: []string{}}}}
		s.prependPath(appDir + "/node26.14.0/bin")
		s.prependPath(appDir + "/pnpm11.22.0/bin")
		s.prependPath("/snap/bin")
		s.prependPath("/usr/local/go/bin")
		s.prependPath(appDir + "/uv0.9.0/bin")
		Expect(s.result.Environment.PathPrepend).To(Equal([]string{
			appDir + "/uv0.9.0/bin", appDir + "/pnpm11.22.0/bin", appDir + "/node26.14.0/bin", "/usr/local/go/bin", "/snap/bin",
		}))
	})

	It("allows a project nested under a Go workspace root to select its own toolchain", func() {
		root := GinkgoT().TempDir()
		fixture(root, "go.work", "go 1.26.0\nuse .\n")
		packageFile := fixture(root, "site/package.json", `{"name":"independent"}`)
		project, err := discover(filepath.Dir(packageFile))
		Expect(err).NotTo(HaveOccurred())
		Expect(project.root).To(Equal(filepath.Dir(packageFile)))
	})

	It("discovers other ecosystems declared in a Go workspace member", func() {
		root := GinkgoT().TempDir()
		fixture(root, "go.work", "go 1.26.0\nuse ./service\n")
		fixture(root, "service/go.mod", "module example.com/service\ngo 1.26.0\n")
		fixture(root, "service/package.json", `{"name":"workspace-tooling"}`)
		p, err := discover(root)
		Expect(err).NotTo(HaveOccurred())
		projects, err := workspaceProjects(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(projects).To(HaveLen(2))
		Expect(projects[1].project.node).NotTo(BeNil())
		Expect(projects[1].covered).To(Equal(goEcosystem))
	})

	DescribeTable("limits setup to the chosen ecosystems",
		func(only []string, want ecosystems, problem string) {
			got, err := parseEcosystems(only)
			if problem != "" {
				Expect(err).To(MatchError(ContainSubstring(problem)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("all by default", nil, ecosystems(0), ""),
		Entry("one", []string{"go"}, goEcosystem, ""),
		Entry("Java, by either build tool", []string{"java", "node"}, mavenEcosystem|gradleEcosystem|nodeEcosystem, ""),
		Entry("an unknown one", []string{"rust"}, ecosystems(0), `unknown ecosystem "rust"`),
	)

	It("skips the package install of a project that is also a Go module", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		fixture(root, "go.mod", "module example.com/app\n")
		// An unsupported manager fails Node setup, so success shows that it did not run.
		fixture(root, "package.json", `{"packageManager":"yarn@4.0.0"}`)
		p, err := discover(root)
		Expect(err).NotTo(HaveOccurred())
		s := &setup{project: p, only: pythonEcosystem}
		Expect(s.installProject(ctx, 0)).To(Succeed())
		s.only = nodeEcosystem
		Expect(s.installProject(ctx, 0)).To(MatchError(ContainSubstring("unsupported package manager")))
	})

	DescribeTable("selects development installs",
		func(manager string, locked bool, expected []string) {
			Expect(nodeInstallArgs(manager, locked)).To(Equal(expected))
		},
		Entry("npm with a lockfile", "npm", true, []string{"ci", "--include=dev"}),
		Entry("npm without a lockfile", "npm", false, []string{"install", "--include=dev"}),
		Entry("pnpm with a lockfile", "pnpm", true, []string{"install", "--frozen-lockfile", "--prod=false"}),
		Entry("pnpm without a lockfile", "pnpm", false, []string{"install", "--no-frozen-lockfile", "--prod=false"}),
	)
})

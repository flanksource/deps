package installer

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/config"
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("containerd installation", func() {
	var defaults *types.DepsConfig
	var inst *Installer
	BeforeEach(func() {
		var err error
		defaults, err = config.LoadDefaultConfig()
		Expect(err).NotTo(HaveOccurred())
		inst = NewWithConfig(defaults, WithAppDir(GinkgoT().TempDir()), WithOS("linux", "amd64"))
	})

	It("includes ctr, shim and the standalone runc runtime", func() {
		tools, err := inst.ResolveInstallTools([]string{"containerd"})
		Expect(err).NotTo(HaveOccurred())
		Expect(tools).To(Equal([]ToolSpec{{Name: "containerd"}, {Name: "runc"}}))
		Expect(defaults.Registry["containerd"].Symlinks).To(ConsistOf("containerd", "ctr", "containerd-shim-runc-v2"))
	})

	It("rejects unknown snapshotters through the Go installer", func() {
		result, err := inst.InstallWithResult("containerd[unknown]", "", nil)
		Expect(err).To(MatchError(ContainSubstring("does not declare extra")))
		Expect(result.Status).To(Equal(types.InstallStatusFailed))
	})

	It("rejects conflicting profiles before scheduling installs", func() {
		_, err := inst.ResolveInstallTools([]string{"containerd[btrfs]", "containerd[zfs]"})
		Expect(err).To(MatchError(ContainSubstring("conflicting extras")))
	})

	It("marks the task failed when an installed package refuses a profile write", func() {
		inst.options.BinDir = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(inst.options.BinDir, "containerd"), nil, 0644)).To(Succeed())
		app := filepath.Join(inst.options.AppDir, "containerd")
		Expect(os.Mkdir(app, 0755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(app, "config-btrfs.toml"), []byte("modified"), 0644)).To(Succeed())

		installTask := &task.Task{}
		result, err := inst.InstallWithResult("containerd[btrfs]", "any", installTask)
		Expect(err).To(MatchError(ContainSubstring("refusing to overwrite modified")))
		Expect(result.Status).To(Equal(types.InstallStatusFailed))
		Expect(installTask.Status()).To(Equal(task.StatusFailed))
	})

	It("marks the shared task failed when an installed package's bundled runtime fails", func() {
		inst.options.BinDir = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(inst.options.BinDir, "containerd"), nil, 0644)).To(Succeed())
		runtime := defaults.Registry["runc"]
		runtime.Manager = "unknown-manager"
		defaults.Registry["runc"] = runtime

		installTask := &task.Task{}
		result, err := inst.InstallWithResult("containerd", "any", installTask)
		Expect(err).To(MatchError(ContainSubstring("install runc for containerd")))
		Expect(result.Status).To(Equal(types.InstallStatusFailed))
		Expect(installTask.Status()).To(Equal(task.StatusFailed))
	})

	DescribeTable("leaves the application directory intact when a profile was edited", func(asset string) {
		const version = "v2.2.1"
		inst.options.TmpDir = GinkgoT().TempDir()
		inst.options.BinDir = GinkgoT().TempDir()
		pkg := defaults.Registry["containerd"]
		app := filepath.Join(inst.options.AppDir, pkg.Name)
		profile := filepath.Join(app, "config-zfs.toml")
		Expect(os.Mkdir(app, 0755)).To(Succeed())
		Expect(os.WriteFile(profile, []byte("modified"), 0644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(app, "existing-binary"), nil, 0644)).To(Succeed())

		resolution := &types.Resolution{Package: pkg, Version: version}
		var err error
		if asset == "" {
			_, err = inst.downloadPackage(context.Background(), pkg.Name, version, resolution, &task.Task{})
		} else {
			archive := filepath.Join(inst.options.TmpDir, "containerd.tar")
			file, createErr := os.Create(archive)
			Expect(createErr).NotTo(HaveOccurred())
			writer := tar.NewWriter(file)
			Expect(writer.WriteHeader(&tar.Header{Name: asset, Mode: 0755})).To(Succeed())
			Expect(writer.Close()).To(Succeed())
			Expect(file.Close()).To(Succeed())
			_, err = inst.handleArchiveInstallation(archive, pkg.Name, version, resolution, pkg, &task.Task{})
		}
		Expect(err).To(MatchError(ContainSubstring("modified containerd" + string(filepath.Separator) + "config-zfs.toml")))
		Expect(os.ReadFile(profile)).To(Equal([]byte("modified")))
		Expect(filepath.Join(app, "existing-binary")).To(BeAnExistingFile())
	},
		Entry("single archive directory", "bin/containerd"),
		Entry("flat archive", "containerd"),
		Entry("bare binary", ""),
	)

	DescribeTable("installs the selected snapshotter config with independent runtime versions", func(driver string) {
		tools, err := inst.ResolveInstallTools([]string{"containerd[" + driver + "]@v2.2.1", "runc@v1.3.3"})
		Expect(err).NotTo(HaveOccurred())
		Expect(tools).To(HaveLen(2))
		Expect(tools[0].Version).To(Equal("v2.2.1"))
		Expect(tools[1]).To(Equal(ToolSpec{Name: "runc", Version: "v1.3.3"}))
		app := filepath.Join(inst.options.AppDir, "containerd")
		Expect(os.Mkdir(app, 0755)).To(Succeed())
		for range 2 {
			Expect(inst.installExtraFiles(tools[0], defaults.Registry["containerd"])).To(Succeed())
		}
		data, err := os.ReadFile(filepath.Join(app, "config-"+driver+".toml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(And(ContainSubstring("version = 3"), ContainSubstring("required_plugins = [\"io.containerd.snapshotter.v1."+driver+"\"]"), ContainSubstring("[plugins.\"io.containerd.cri.v1.images\"]"), ContainSubstring("snapshotter = \""+driver+"\"")))
		Expect(os.WriteFile(filepath.Join(app, "config-"+driver+".toml"), []byte("modified"), 0644)).To(Succeed())
		Expect(inst.installExtraFiles(tools[0], defaults.Registry["containerd"])).To(MatchError(ContainSubstring("refusing to overwrite")))
	}, Entry("Btrfs", "btrfs"), Entry("ZFS", "zfs"))
})

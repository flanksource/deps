package installer

import (
	"os"
	"path/filepath"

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

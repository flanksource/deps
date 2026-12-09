package webassets

import (
	"os"
	"path/filepath"

	"github.com/flanksource/deps/pkg/installer"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Publish", func() {
	It("honors an explicit temporary directory when the app directory is omitted", func() {
		bundle := GinkgoT().TempDir()
		temp := filepath.Join(bundle, "missing")
		_, err := Publish("@example/site", PublishOptions{
			Options:  Options{Directory: bundle, Installer: installer.InstallOptions{TmpDir: temp}},
			Registry: "https://example.test",
		})
		Expect(err).To(MatchError(os.ErrNotExist))
		Expect(err.Error()).To(ContainSubstring(temp))
	})

	It("preserves explicit installer settings while filling default directories", func() {
		defaults := installer.DefaultOptions()
		options := installer.InstallOptions{TmpDir: "custom-tmp", Force: true}
		resolved := (Options{Installer: options}).projectOptions().Installer
		expected := defaults
		expected.TmpDir, expected.Force = options.TmpDir, options.Force
		Expect(resolved).To(Equal(expected))
		Expect((Options{}).projectOptions().Installer).To(Equal(defaults))
	})

	It("excludes staging inside the source, including through a symlink alias", func() {
		root := GinkgoT().TempDir()
		bundle := filepath.Join(root, "bundle")
		assets := filepath.Join(bundle, "deps-assets-pack-keep")
		Expect(os.MkdirAll(assets, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(assets, "app.js"), []byte("export default true"), 0o644)).To(Succeed())
		alias := filepath.Join(root, "alias")
		Expect(os.Symlink(assets, alias)).To(Succeed())
		baseline, err := os.MkdirTemp(root, "deps-assets-pack-")
		Expect(err).NotTo(HaveOccurred())
		version, count, err := stageBundle(os.DirFS(bundle), baseline, "@example/site", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(1))

		stage, err := os.MkdirTemp(alias, "deps-assets-pack-")
		Expect(err).NotTo(HaveOccurred())
		stagedVersion, stagedCount, err := stageBundle(os.DirFS(bundle), stage, "@example/site", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(stagedVersion).To(Equal(version))
		Expect(stagedCount).To(Equal(count))
	})
})

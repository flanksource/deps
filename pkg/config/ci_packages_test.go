package config

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CI tool packages", func() {
	DescribeTable("resolve from their own release repository on every CI and laptop platform",
		func(name, repo, checksumFile string) {
			defaults, err := LoadDefaultConfig()
			Expect(err).NotTo(HaveOccurred())
			pkg, found := defaults.Registry[name]
			Expect(found).To(BeTrue(), "package %s is not registered", name)
			Expect(pkg.Repo).To(Equal(repo))
			Expect(pkg.ChecksumFile).To(Equal(checksumFile))
			for _, platform := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"} {
				Expect(pkg.AssetPatterns).To(HaveKey(platform))
			}
		},
		Entry("k3d", "k3d", "k3d-io/k3d", "checksums.txt"),
		Entry("zizmor publishes no checksum file", "zizmor", "zizmorcore/zizmor", ""),
		Entry("actionlint", "actionlint", "rhysd/actionlint", "actionlint_{{.version}}_checksums.txt"),
		Entry("repomap", "repomap", "flanksource/repomap", "checksums.txt"),
	)
})

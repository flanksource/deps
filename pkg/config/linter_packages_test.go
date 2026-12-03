package config

import (
	"github.com/flanksource/deps/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("registers Gavel linters with their expected executable and version output",
	func(key, manager, executable, versionOutput, expectedVersion string) {
		defaults, err := LoadDefaultConfig()
		Expect(err).NotTo(HaveOccurred())
		pkg, exists := defaults.Registry[key]
		Expect(exists).To(BeTrue(), "package %s must be registered", key)
		Expect(pkg.Manager).To(Equal(manager))
		if pkg.Mode == "directory" {
			Expect(pkg.Symlinks).To(ContainElement("node_modules/.bin/" + executable))
		} else {
			Expect(pkg.Name).To(Equal(executable))
		}
		installed, err := version.ExtractFromOutput(versionOutput, pkg.VersionRegex)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(Equal(expectedVersion))
	},
	Entry("Betterleaks", "betterleaks", "github_release", "betterleaks", "betterleaks version 1.10.1", "1.10.1"),
	Entry("ESLint", "eslint", "npm", "eslint", "v10.16.0", "10.16.0"),
	Entry("Gavel", "gavel", "github_release", "gavel", "gavel v0.0.129 (commit: abc)", "0.0.129"),
	Entry("JSCPD", "jscpd", "npm", "jscpd", "4.3.0", "4.3.0"),
	Entry("Markdownlint", "markdownlint", "npm", "markdownlint", "0.50.1", "0.50.1"),
	Entry("Oxlint", "oxlint", "npm", "oxlint", "Version: 1.96.0", "1.96.0"),
	Entry("Pyright", "pyright", "npm", "pyright", "pyright 1.1.414", "1.1.414"),
	Entry("React Doctor", "react-doctor", "npm", "react-doctor", "0.9.23", "0.9.23"),
	Entry("Ruff", "ruff", "github_release", "ruff", "ruff 0.17.6", "0.17.6"),
	Entry("TypeScript", "typescript", "npm", "tsc", "Version 6.0.3", "6.0.3"),
	Entry("tsc alias", "tsc", "npm", "tsc", "Version 6.0.3", "6.0.3"),
	Entry("TSRS", "tsrs", "npm", "tsrs", "Version 7.1.0-beta (tsrs 7.1.0-beta.tsrs9, microsoft/TypeScript@3e9236361fa9)", "7.1.0-beta.tsrs9"),
	Entry("UIR", "uir", "github_release", "uir", "uir version 1.16.0 (git: abc, built: 2026-11-29T08:19:08Z)", "1.16.0"),
	Entry("Vale", "vale", "github_release", "vale", "vale version 3.29.0", "3.29.0"),
)

var _ = It("lists every external Gavel linter package in the linters extra", func() {
	defaults, err := LoadDefaultConfig()
	Expect(err).NotTo(HaveOccurred())
	Expect(defaults.Registry["gavel"].Extras["linters"]).To(ConsistOf(
		"betterleaks", "eslint", "golangci-lint", "jscpd", "markdownlint", "oxlint",
		"pyright", "react-doctor", "ruff", "typescript", "tsrs", "uir", "vale",
	))
})

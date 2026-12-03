package installer

import (
	"github.com/flanksource/deps/pkg/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("installing package extras", func() {
	inst := NewWithConfig(&types.DepsConfig{Registry: map[string]types.Package{
		"gavel":        {Extras: map[string][]string{"linters": {"eslint", "ruff"}}},
		"eslint":       {Name: "eslint"},
		"eslint-alias": {Name: "eslint"},
		"ruff":         {},
	}})

	It("preserves the parent version and lets an explicit dependency override the extra", func() {
		tools, err := inst.ResolveInstallTools([]string{"gavel[linters]@v0.0.129", "eslint@10.16.0"})
		Expect(err).NotTo(HaveOccurred())
		Expect(tools).To(Equal([]ToolSpec{
			{Name: "gavel", Version: "v0.0.129"}, {Name: "eslint", Version: "10.16.0"}, {Name: "ruff"},
		}))
	})

	It("skips a bundled package when its alias was explicitly requested", func() {
		tools, err := inst.ResolveInstallTools([]string{"gavel[linters]", "eslint-alias"})
		Expect(err).NotTo(HaveOccurred())
		Expect(tools).To(Equal([]ToolSpec{{Name: "gavel"}, {Name: "eslint-alias"}, {Name: "ruff"}}))
	})

	DescribeTable("rejects invalid selections before scheduling installs",
		func(spec, message string) {
			_, err := inst.ResolveInstallTools([]string{spec})
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("unknown extra", "gavel[unknown]", `package "gavel" does not declare extra "unknown"`),
		Entry("empty extra", "gavel[]", `invalid package extra`),
		Entry("missing closing bracket", "gavel[linters", `invalid package extra`),
	)
})

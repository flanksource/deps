package cmd

import (
	"bytes"
	"encoding/json"
	"path/filepath"

	"github.com/flanksource/deps/pkg/projectenv"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("deps use output", func() {
	env := projectenv.Environment{
		Set:         map[string]string{"JAVA_HOME": "/example/O'Brian JDK"},
		Unset:       []string{"VIRTUAL_ENV"},
		PathPrepend: []string{"/example/managed/bin"},
	}

	It("quotes shell values and deduplicates the managed path", func() {
		code := shellEnvironment(env, []string{"PATH=/usr/bin:/example/managed/bin"})
		Expect(code).To(ContainSubstring(`export JAVA_HOME='/example/O'"'"'Brian JDK'`))
		Expect(code).To(ContainSubstring(`export PATH='/example/managed/bin:/usr/bin'`))
		Expect(code).To(ContainSubstring("unset VIRTUAL_ENV\n"))
	})

	It("looks up the interactive shell instead of printing activation instructions", func() {
		missing := filepath.Join(GinkgoT().TempDir(), "missing-shell")
		GinkgoT().Setenv("SHELL", missing)
		var output bytes.Buffer

		err := finishUse(&output, projectenv.Result{Environment: env}, true, false, false)

		Expect(err).To(MatchError(ContainSubstring(missing)))
		Expect(output.String()).To(BeEmpty())
	})

	DescribeTable("prints one JSON document for automation",
		func(interactive, jsonFlag bool) {
			var output bytes.Buffer
			result := projectenv.Result{
				ProjectDir:  "/project",
				Tools:       []projectenv.Tool{{Name: "node", Version: "24.0.0", Path: "/example/managed/bin/node"}},
				Environment: env,
			}
			GinkgoT().Setenv("SHELL", filepath.Join(GinkgoT().TempDir(), "missing-shell"))
			Expect(finishUse(&output, result, interactive, jsonFlag, false)).To(Succeed())
			var decoded projectenv.Result
			Expect(json.Unmarshal(output.Bytes(), &decoded)).To(Succeed())
			Expect(decoded).To(Equal(result))
		},
		Entry("when stdout is redirected", false, false),
		Entry("when --json is explicit in a terminal", true, true),
	)
})

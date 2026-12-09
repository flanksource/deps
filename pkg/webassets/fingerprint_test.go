package webassets

import (
	"io/fs"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("FingerprintInputs", func() {
	var files fstest.MapFS
	var inputs BuildInputs

	BeforeEach(func() {
		files = fstest.MapFS{
			"src/app.ts":     {Data: []byte("export const app = 'demo'")},
			"pnpm-lock.yaml": {Data: []byte("lockfileVersion: '9.0'")},
			"backend.go":     {Data: []byte("package backend")},
		}
		inputs = BuildInputs{
			Paths:  []string{"src/app.ts", "pnpm-lock.yaml"},
			Values: map[string]string{"profile": "production", "node": "24"},
		}
	})

	It("ignores input order, duplicates, and unrelated files", func() {
		before, err := FingerprintInputs(files, inputs)
		Expect(err).NotTo(HaveOccurred())
		Expect(before).To(MatchRegexp(`^[a-f0-9]{64}$`))
		inputs.Paths = []string{"pnpm-lock.yaml", "src/app.ts", "src/app.ts"}
		files["backend.go"].Data = []byte("package unrelated")
		Expect(FingerprintInputs(files, inputs)).To(Equal(before))
	})

	DescribeTable("changes the key when a build input changes", func(change func(fstest.MapFS, *BuildInputs)) {
		before, err := FingerprintInputs(files, inputs)
		Expect(err).NotTo(HaveOccurred())
		change(files, &inputs)
		Expect(FingerprintInputs(files, inputs)).NotTo(Equal(before))
	},
		Entry("file contents", func(files fstest.MapFS, _ *BuildInputs) {
			files["src/app.ts"].Data = []byte("export const app = 'updated'")
		}),
		Entry("file path", func(files fstest.MapFS, inputs *BuildInputs) {
			files["src/main.ts"] = files["src/app.ts"]
			inputs.Paths[0] = "src/main.ts"
		}),
		Entry("build profile", func(_ fstest.MapFS, inputs *BuildInputs) {
			inputs.Values["profile"] = "debug"
		}),
		Entry("file replaced with a symlink", func(files fstest.MapFS, _ *BuildInputs) {
			files["src/app.ts"] = &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("main.ts")}
		}),
	)

	DescribeTable("identifies invalid inputs", func(path, problem string) {
		inputs.Paths = []string{path}
		_, err := FingerprintInputs(files, inputs)
		Expect(err).To(MatchError(And(ContainSubstring(path), ContainSubstring(problem))))
	},
		Entry("missing file", "src/missing.ts", "file does not exist"),
		Entry("parent traversal", "../other/src/app.ts", "invalid path"),
		Entry("directory", "src", "expected a file"),
	)
})

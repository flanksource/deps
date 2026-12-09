package webassets

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const testManifestPath = "site/assets-release.json"

var _ = Describe("Checkout asset releases", func() {
	It("selects the newest reachable stable release by source commit", func(ctx SpecContext) {
		root := newGitCheckout(ctx)
		git := func(args ...string) string { return checkoutGit(ctx, root, args...) }
		first := git("rev-parse", "HEAD")
		recordAssetRelease(ctx, root, "v1.9.0", first, checkoutPin())
		git("switch", "--detach", first)
		git("commit", "--allow-empty", "-m", "next source")
		current := git("rev-parse", "HEAD")
		want := recordAssetRelease(ctx, root, "v1.10.0", current, checkoutPin())
		git("switch", "--detach", first)
		git("commit", "--allow-empty", "-m", "unrelated branch")
		other := git("rev-parse", "HEAD")
		recordAssetRelease(ctx, root, "v2.0.0", other, checkoutPin())
		recordAssetRelease(ctx, root, "v3.0.0-rc.1", current, checkoutPin())

		selected, err := ResolveAssetRelease(ctx, CheckoutOptions{
			Directory: root, Revision: current, ManifestPath: testManifestPath,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(selected).To(Equal(want))
	})

	It("rejects an invalid manifest for a stable release", func(ctx SpecContext) {
		root := newGitCheckout(ctx)
		source := checkoutGit(ctx, root, "rev-parse", "HEAD")
		pin := checkoutPin()
		pin.Integrity = ""
		recordAssetRelease(ctx, root, "v1.0.0", source, pin)

		_, err := ResolveAssetRelease(ctx, CheckoutOptions{
			Directory: root, Revision: source, ManifestPath: testManifestPath,
		})
		Expect(err).To(MatchError(ContainSubstring("requires a SHA-512 integrity pin")))
	})

	It("opens assets through checkout selection and reports a missing release before provisioning tools", func(ctx SpecContext) {
		_, err := Open(Package{}, Options{
			Context: ctx, Checkout: &CheckoutOptions{Directory: newGitCheckout(ctx), Revision: "HEAD"},
		})
		Expect(err).To(MatchError(ErrNoAssetRelease))
	})

	It("rejects a registry tag combined with checkout selection", func() {
		_, err := Open(Package{}, Options{Tag: "bundle", Checkout: &CheckoutOptions{}})
		Expect(err).To(MatchError(ContainSubstring("checkout selection cannot be combined")))
	})
})

func checkoutPin() Package {
	return Package{
		Name: "@example/site", Version: "1.0.0",
		Integrity: "sha512-" + strings.Repeat("A", 86) + "==",
	}
}

func newGitCheckout(ctx context.Context) string {
	GinkgoHelper()
	root := GinkgoT().TempDir()
	checkoutGit(ctx, root, "init", "-b", "main")
	checkoutGit(ctx, root, "config", "user.name", "Fixture")
	checkoutGit(ctx, root, "config", "user.email", "fixture@example.test")
	checkoutGit(ctx, root, "commit", "--allow-empty", "-m", "source")
	return root
}

func recordAssetRelease(ctx context.Context, root, tag, source string, pin Package) Release {
	GinkgoHelper()
	release := Release{Version: tag, SourceCommit: source, Asset: pin}
	data, err := json.Marshal(release)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.MkdirAll(filepath.Join(root, filepath.Dir(testManifestPath)), 0o755)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(root, testManifestPath), data, 0o644)).To(Succeed())
	checkoutGit(ctx, root, "add", testManifestPath)
	checkoutGit(ctx, root, "commit", "-m", "release "+tag)
	checkoutGit(ctx, root, "tag", tag)
	return release
}

func checkoutGit(ctx context.Context, root string, args ...string) string {
	GinkgoHelper()
	out, err := toolOutput(ctx, "git", nil, root, args...)
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(string(out))
}

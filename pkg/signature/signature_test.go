package signature

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSignature(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Signature")
}

var _ = Describe("Key", func() {
	It("bundles Adoptium's release key", func() {
		keyring, err := Key("adoptium")
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring).To(HaveLen(1))
		Expect(hex.EncodeToString(keyring[0].PrimaryKey.Fingerprint)).To(Equal("3b04d753c9050d9a5d343f39843c48a565f8f04b"))
	})

	It("rejects a name that is not bundled", func() {
		_, err := Key("nobody")
		Expect(err).To(MatchError(ContainSubstring(`unknown signature key "nobody"`)))
	})
})

var _ = Describe("VerifyFile", func() {
	var (
		signer *openpgp.Entity
		path   string
		sig    bytes.Buffer
	)

	BeforeEach(func() {
		var err error
		signer, err = openpgp.NewEntity("publisher", "", "publisher@example.com", nil)
		Expect(err).NotTo(HaveOccurred())
		path = filepath.Join(GinkgoT().TempDir(), "asset")
		Expect(os.WriteFile(path, []byte("release"), 0o600)).To(Succeed())
		sig.Reset()
		Expect(openpgp.DetachSign(&sig, signer, bytes.NewReader([]byte("release")), nil)).To(Succeed())
	})

	It("accepts the file the key signed", func() {
		Expect(VerifyFile(path, &sig, openpgp.EntityList{signer})).To(Succeed())
	})

	It("rejects a changed file", func() {
		Expect(os.WriteFile(path, []byte("tampered"), 0o600)).To(Succeed())
		Expect(VerifyFile(path, &sig, openpgp.EntityList{signer})).To(MatchError(ContainSubstring("invalid signature")))
	})

	It("rejects a signature by another key", func() {
		adoptium, err := Key("adoptium")
		Expect(err).NotTo(HaveOccurred())
		Expect(VerifyFile(path, &sig, adoptium)).To(MatchError(ContainSubstring("invalid signature")))
	})
})

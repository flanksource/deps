// Package signature checks downloaded files against detached OpenPGP signatures.
package signature

import (
	"embed"
	"fmt"
	"io"
	"os"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// keys holds the publishers' public keys, one ASCII-armored file per name:
//   - adoptium: Eclipse Temurin releases, fingerprint
//     3B04D753C9050D9A5D343F39843C48A565F8F04B
//
//go:embed keys/*.asc
var keys embed.FS

// Key returns the bundled public key called name, as signature_key names it.
func Key(name string) (openpgp.EntityList, error) {
	f, err := keys.Open("keys/" + name + ".asc")
	if err != nil {
		return nil, fmt.Errorf("unknown signature key %q: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	return openpgp.ReadArmoredKeyRing(f)
}

// VerifyFile returns an error unless signature is a valid binary detached
// signature of the file at path by one of the keys in keyring.
func VerifyFile(path string, signature io.Reader, keyring openpgp.EntityList) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := openpgp.CheckDetachedSignature(keyring, f, signature, nil); err != nil {
		return fmt.Errorf("invalid signature: %w", err)
	}
	return nil
}

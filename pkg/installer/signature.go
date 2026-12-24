package installer

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"

	depshttp "github.com/flanksource/deps/pkg/http"
	"github.com/flanksource/deps/pkg/signature"
)

// verifySignature checks the file downloaded from url against the detached
// signature published beside it, for packages that name a signature_key. It
// removes the file when the check fails, so nothing goes on to use it.
func (i *Installer) verifySignature(url, dest, keyName string, t *task.Task) (err error) {
	if keyName == "" {
		return nil
	}
	defer func() {
		if err != nil {
			_ = os.Remove(dest)
			err = fmt.Errorf("signature verification failed for %s: %w", filepath.Base(url), err)
		}
	}()

	keyring, err := signature.Key(keyName)
	if err != nil {
		return err
	}
	resp, err := depshttp.GetHttpClient(depshttp.WithTimeout(i.options.Timeout)).Get(url + ".sig")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s.sig returned %s", url, resp.Status)
	}
	if err := signature.VerifyFile(dest, resp.Body, keyring); err != nil {
		return err
	}
	t.Infof("✓ Signature verified: %s", keyName)
	return nil
}

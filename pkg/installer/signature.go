package installer

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/flanksource/clicky/task"

	"github.com/flanksource/deps/pkg/cache"
	depshttp "github.com/flanksource/deps/pkg/http"
	"github.com/flanksource/deps/pkg/signature"
	"github.com/flanksource/deps/pkg/types"
)

// downloadSigned downloads to a directory of its own beside dest, and moves the
// file to dest only once its signature is verified. A refused download so never
// replaces an installed file, and is not reused from the cache.
func (i *Installer) downloadSigned(downloadURL, dest, checksumURL string, resolution *types.Resolution, t *task.Task) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", filepath.Dir(dest), err)
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(dest), ".deps-verify-*")
	if err != nil {
		return fmt.Errorf("failed to create staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	// The cache is keyed by file name, so the staged file keeps dest's.
	staged := filepath.Join(stageDir, filepath.Base(dest))
	if err := i.downloadWithChecksum(downloadURL, staged, checksumURL, resolution, t); err != nil {
		return err
	}
	if err := i.verifySignature(downloadURL, staged, resolution.Package.SignatureKey, t); err != nil {
		err = fmt.Errorf("signature verification failed for %s: %w", filepath.Base(downloadURL), err)
		if cached, ok := cache.IsCached(i.options.CacheDir, downloadURL, filepath.Base(dest)); ok {
			err = errors.Join(err, os.Remove(cached))
		}
		return err
	}
	return os.Rename(staged, dest)
}

// verifySignature checks file, downloaded from downloadURL, against the
// detached signature published beside it.
func (i *Installer) verifySignature(downloadURL, file, keyName string, t *task.Task) error {
	keyring, err := signature.Key(keyName)
	if err != nil {
		return err
	}
	sigURL, err := signatureURL(downloadURL)
	if err != nil {
		return err
	}
	resp, err := depshttp.GetHttpClient(depshttp.WithTimeout(i.options.Timeout)).Get(sigURL)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s.sig returned %s", filepath.Base(downloadURL), resp.Status)
	}
	if err := signature.VerifyFile(file, resp.Body, keyring); err != nil {
		return err
	}
	t.Infof("✓ Signature verified: %s", keyName)
	return nil
}

// signatureURL appends .sig to the path of downloadURL and keeps its query.
func signatureURL(downloadURL string) (string, error) {
	u, err := url.Parse(downloadURL)
	if err != nil {
		return "", err
	}
	u.Path += ".sig"
	if u.RawPath != "" {
		u.RawPath += ".sig"
	}
	u.Fragment = ""
	return u.String(), nil
}

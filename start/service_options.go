package start

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/flanksource/deps/pkg/types"
)

func validateServiceOptions(spec types.ServiceSpec, options Options) error {
	for name, value := range options.Ports {
		found := false
		for _, port := range spec.Ports {
			if port.Name == name {
				found = true
			}
		}
		if !found || value < 1 || value > 65535 {
			return fmt.Errorf("invalid port override %s=%d", name, value)
		}
	}
	primary, _ := spec.PrimaryPort()
	if port, ok := options.Ports[primary.Name]; ok && options.Port != 0 && port != options.Port {
		return fmt.Errorf("conflicting primary port overrides")
	}
	if _, ok := spec.Parameters["ldif-file"]; ok {
		if ldif := options.Parameters["ldif-file"]; !filepath.IsAbs(ldif) {
			return fmt.Errorf("parameter ldif-file must be a non-empty absolute path, got %q", ldif)
		}
	}
	enabled, _ := strconv.ParseBool(options.Parameters["tls"])
	if !enabled {
		return nil
	}
	dir := options.Parameters["tls-dir"]
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("tls-dir must be an absolute certificate directory")
	}
	if spec.Docker == nil {
		return nil
	}
	for target := range spec.Docker.Files {
		if !strings.HasPrefix(target, "/tls/") {
			continue
		}
		name := strings.TrimPrefix(target, "/tls/")
		if err := validateTLSFile(dir, name); err != nil {
			return fmt.Errorf("TLS certificate %s: %w", name, err)
		}
	}
	return nil
}

func validateTLSFile(dir, name string) error {
	path := filepath.Join(dir, name)
	switch {
	case name == "ca.crt":
		pem, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			return fmt.Errorf("%s contains no PEM certificate", path)
		}
	case strings.HasSuffix(name, ".crt"):
		_, err := tls.LoadX509KeyPair(path, filepath.Join(dir, strings.TrimSuffix(name, ".crt")+".key"))
		return err
	case strings.HasSuffix(name, ".pem"):
		_, err := tls.LoadX509KeyPair(path, path)
		return err
	default:
		_, err := os.Stat(path)
		return err
	}
	return nil
}

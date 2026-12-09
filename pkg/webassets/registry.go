package webassets

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
)

const defaultRegistry = "https://registry.npmjs.org"

var packageName = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)

func (p Package) validate() error {
	if err := validateName(p.Name); err != nil {
		return err
	}
	if _, err := semver.StrictNewVersion(p.Version); err != nil {
		return fmt.Errorf("%s requires an exact version: %w", p.Name, err)
	}
	sri, ok := strings.CutPrefix(p.Integrity, "sha512-")
	value, err := base64.StdEncoding.DecodeString(sri)
	if !ok || err != nil || len(value) != sha512.Size {
		return fmt.Errorf("%s@%s requires a SHA-512 integrity pin", p.Name, p.Version)
	}
	return nil
}

func validateName(name string) error {
	if len(name) > 214 || !packageName.MatchString(name) {
		return fmt.Errorf("invalid npm package name %q", name)
	}
	return nil
}

func registryURL(registry string) (*url.URL, error) {
	if registry == "" {
		registry = defaultRegistry
	}
	u, err := url.Parse(registry)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("registry must be an HTTP(S) URL without credentials, query, or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/"
	return u, nil
}

func registryArgs(registry *url.URL, name string) []string {
	args := []string{"--registry=" + registry.String()}
	if scope, _, ok := strings.Cut(name, "/"); ok {
		args = append(args, "--"+scope+":registry="+registry.String())
	}
	return args
}

func registryEnv(env []string, registry *url.URL, explicit bool, name, manager string) ([]string, error) {
	token := os.Getenv("NODE_AUTH_TOKEN")
	if !explicit || token == "" {
		return env, nil
	}
	if registry.Scheme != "https" {
		return nil, fmt.Errorf("registry must use HTTPS when NODE_AUTH_TOKEN is set")
	}
	if manager == "npm" {
		key := "npm_config_//" + registry.Host + registry.EscapedPath() + ":_authToken"
		return append(env, key+"="+token), nil
	}
	scope, _, ok := strings.Cut(name, "/")
	if !ok {
		scope = "@"
	}
	auth := map[string]map[string]map[string]string{}
	current := os.Getenv("pnpm_config__auth")
	if current == "" {
		current = os.Getenv("PNPM_CONFIG__AUTH")
	}
	if current != "" {
		if err := json.Unmarshal([]byte(current), &auth); err != nil || auth == nil {
			return nil, fmt.Errorf("pnpm_config__auth must contain registry credentials as a JSON object")
		}
	}
	key := registry.String()
	if auth[key] == nil {
		auth[key] = make(map[string]map[string]string)
	}
	auth[key][scope] = map[string]string{"authToken": token}
	data, err := json.Marshal(auth)
	if err != nil {
		return nil, err
	}
	return append(env, "pnpm_config__auth="+string(data)), nil
}

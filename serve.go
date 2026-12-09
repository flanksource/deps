package deps

import (
	"net/http"

	"github.com/flanksource/deps/pkg/webassets"
)

type (
	AssetPackage = webassets.Package
	ServeOptions = webassets.Options
)

// Serve returns the web handler for a pinned npm bundle, embedded filesystem, or Vite dev server.
func Serve(pkg AssetPackage, opts ServeOptions) (http.Handler, error) {
	return webassets.Serve(pkg, opts)
}

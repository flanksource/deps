package deps

import (
	"context"
	"net/http"

	"github.com/flanksource/deps/pkg/webassets"
)

type (
	AssetPackage         = webassets.Package
	AssetBundle          = webassets.Bundle
	AssetRelease         = webassets.Release
	AssetCheckoutOptions = webassets.CheckoutOptions
	ServeOptions         = webassets.Options
)

// WebAssetsBaseEnv names the template of locally built bundles, such as
// /cache/{binary}/.bin/web-assets, that OpenAssets and Serve prefer.
const WebAssetsBaseEnv = webassets.WebAssetsBaseEnv

// ResolveAssetRelease selects a release manifest for a Go source checkout.
func ResolveAssetRelease(ctx context.Context, opts AssetCheckoutOptions) (AssetRelease, error) {
	return webassets.ResolveAssetRelease(ctx, opts)
}

// OpenAssets resolves a verified web bundle for Go handlers that serve their own pages.
func OpenAssets(pkg AssetPackage, opts ServeOptions) (AssetBundle, error) {
	return webassets.Open(pkg, opts)
}

// Serve returns the web handler for a pinned npm bundle, checkout, embedded filesystem, or Vite dev server.
func Serve(pkg AssetPackage, opts ServeOptions) (http.Handler, error) {
	return webassets.Serve(pkg, opts)
}

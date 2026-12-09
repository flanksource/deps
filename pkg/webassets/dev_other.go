//go:build !darwin && !linux

package webassets

import (
	"fmt"
	"net/http"
)

func serveDev(Options) (http.Handler, error) {
	return nil, fmt.Errorf("dev mode supports macOS and Linux")
}

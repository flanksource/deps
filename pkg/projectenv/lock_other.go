//go:build !darwin && !linux

package projectenv

import (
	"context"
	"fmt"
	"os"
)

func lockProject(context.Context, string, string) (*os.File, error) {
	return nil, fmt.Errorf("deps use supports macOS and Linux")
}

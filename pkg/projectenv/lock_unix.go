//go:build darwin || linux

package projectenv

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func lockProject(ctx context.Context, appDir, project string) (*os.File, error) {
	canonical, err := filepath.EvalSymlinks(project)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(appDir, ".deps-locks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(canonical)))
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	interval := time.NewTicker(100 * time.Millisecond)
	defer interval.Stop()
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = file.Close()
			return nil, fmt.Errorf("lock project %s: %w", project, err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("wait for project %s: %w", project, ctx.Err())
		case <-interval.C:
		}
	}
}

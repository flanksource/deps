//go:build darwin || linux

package webassets

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/flanksource/deps/pkg/projectenv"
)

func serveDev(opts Options) (http.Handler, error) {
	if opts.Context == nil || opts.Context.Done() == nil {
		return nil, fmt.Errorf("dev mode requires a cancellable serve context")
	}
	dir, err := commandDirectory(opts.Directory)
	if err != nil {
		return nil, err
	}
	opts.Directory = dir
	result, err := projectenv.UseNode(opts.Context, opts.projectOptions())
	if err != nil {
		return nil, err
	}
	manager := result.Tools[len(result.Tools)-1]
	args := []string{"exec"}
	if manager.Name == "npm" {
		args = append(args, "--no", "--")
	}
	addr, port, err := devAddress()
	if err != nil {
		return nil, err
	}
	args = append(args, "vite", "--host", "127.0.0.1", "--port", port, "--strictPort")
	env := result.Environment.Apply(os.Environ())
	cmd := exec.CommandContext(opts.Context, manager.Path, args...)
	cmd.Dir, cmd.Env = dir, append(env, opts.DevEnv...)
	cmd.Stdout, cmd.Stderr = opts.Output, opts.Output
	if err := startVite(cmd, addr); err != nil {
		return nil, err
	}
	return httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addr}), nil
}

func devAddress() (string, string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}
	address := listener.Addr().(*net.TCPAddr)
	return address.String(), fmt.Sprint(address.Port), listener.Close()
}

func startVite(cmd *exec.Cmd, addr string) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Vite: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	if err := waitForVite(addr, done); err != nil {
		_ = cmd.Cancel()
		return err
	}
	return nil
}

func waitForVite(addr string, done <-chan error) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("dev server exited before becoming ready: %w", err)
			}
			return fmt.Errorf("dev server exited before becoming ready")
		case <-deadline.C:
			return fmt.Errorf("dev server did not listen on %s within 30 seconds", addr)
		case <-ticker.C:
			conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
			if err == nil {
				return conn.Close()
			}
		}
	}
}

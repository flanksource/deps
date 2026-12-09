//go:build darwin || linux

package webassets

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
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

//go:embed dev.mjs
var viteLauncher string

var errVitePortInUse = errors.New("dev server port is already in use")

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
	env := append(result.Environment.Apply(os.Environ()), opts.DevEnv...)
	const attempts = 3
	for range attempts {
		addr, port, err := devAddress()
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(opts.Context, result.Tools[0].Path, "--input-type=module", "--eval", viteLauncher, "--", port)
		cmd.Dir, cmd.Env = dir, env
		cmd.Stdout, cmd.Stderr = opts.Output, opts.Output
		err = startVite(opts.Context, cmd)
		if errors.Is(err, errVitePortInUse) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addr}), nil
	}
	return nil, fmt.Errorf("start Vite after %d port allocations: %w", attempts, errVitePortInUse)
}

func devAddress() (string, string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}
	address := listener.Addr().(*net.TCPAddr)
	return address.String(), fmt.Sprint(address.Port), listener.Close()
}

func startVite(ctx context.Context, cmd *exec.Cmd) error {
	ready, signal, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create Vite readiness pipe: %w", err)
	}
	defer func() { _ = ready.Close() }()
	cmd.ExtraFiles = []*os.File{signal} // File descriptor 3 in dev.mjs.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	err = cmd.Start()
	_ = signal.Close()
	if err != nil {
		return fmt.Errorf("start Vite: %w", err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		close(exited)
	}()
	err = waitForVite(ctx, ready, exited)
	if err == nil {
		return nil
	}
	select {
	case <-exited:
	default:
		_ = cmd.Cancel()
		<-exited
	}
	if errors.Is(err, io.EOF) {
		if exitErr != nil {
			return fmt.Errorf("dev server exited before becoming ready: %w", exitErr)
		}
		return errors.New("dev server exited before becoming ready")
	}
	return err
}

func waitForVite(ctx context.Context, ready *os.File, exited <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = ready.Close() })
	defer stop()
	var signal [1]byte
	_, err := io.ReadFull(ready, signal[:])
	if errors.Is(err, io.EOF) {
		select {
		case <-exited:
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("wait for Vite readiness: %w", ctx.Err())
	}
	if err != nil {
		return err
	}
	switch signal[0] {
	case 'R':
		select {
		case <-exited:
			return io.EOF
		default:
			return nil
		}
	case 'B':
		return errVitePortInUse
	default:
		return fmt.Errorf("unexpected Vite readiness signal %q", signal[0])
	}
}

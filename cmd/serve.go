package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/webassets"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(newServeCommand())
}

func newServeCommand() *cobra.Command {
	var opts webassets.Options
	var addr, registry string
	cmd := &cobra.Command{
		Use:   "serve [pin.json | package --tag tag]",
		Short: "Serve a pinned web bundle or a local Vite project",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pin, err := servePin(args, opts)
			if err != nil {
				return err
			}
			if registry != "" {
				pin.Registry = registry
			}
			opts := opts
			opts.Context, opts.Output = cmd.Context(), cmd.ErrOrStderr()
			opts.Config, opts.Installer = GetDepsConfig(), newCLIInstaller().GetOptions()
			return serveHTTP(pin, opts, addr)
		},
	}
	cmd.Flags().BoolVar(&opts.Dev, "dev", false, "Run the local Vite project with hot reload")
	cmd.Flags().StringVar(&opts.Tag, "tag", "", "Resolve an npm dist-tag for the named package")
	cmd.Flags().StringVar(&opts.Directory, "dir", ".", "Vite project directory")
	cmd.Flags().StringVar(&opts.Root, "root", "dist", "Web root inside the installed package")
	cmd.Flags().StringVar(&registry, "registry", "", "Override the npm registry URL in the bundle pin")
	cmd.Flags().StringVar(&addr, "listen", "127.0.0.1:8080", "HTTP listen address")
	cmd.AddCommand(newServePublishCommand())
	cmd.AddCommand(newServeFetchCommand())
	cmd.AddCommand(newServeFingerprintCommand())
	return cmd
}

func servePin(args []string, opts webassets.Options) (webassets.Package, error) {
	var pin webassets.Package
	if opts.Dev && len(args) == 0 && opts.Tag == "" {
		return pin, nil
	}
	if len(args) != 1 || opts.Dev {
		return pin, fmt.Errorf("provide a bundle pin file or use --dev")
	}
	if opts.Tag != "" {
		return webassets.Package{Name: args[0]}, nil
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return pin, err
	}
	if err := json.Unmarshal(data, &pin); err != nil {
		return pin, fmt.Errorf("read bundle pin %s: %w", args[0], err)
	}
	return pin, nil
}

func newServeFetchCommand() *cobra.Command {
	var directory string
	cmd := &cobra.Command{
		Use:   "fetch <pin.json>",
		Short: "Stage a verified web bundle from its npm pin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := webassets.Options{
				Context: cmd.Context(), Output: cmd.ErrOrStderr(), Pinned: true,
				Config: GetDepsConfig(), Installer: newCLIInstaller().GetOptions(),
			}
			pin, err := servePin(args, opts)
			if err != nil {
				return err
			}
			bundle, err := webassets.Open(pin, opts)
			if err != nil {
				return err
			}
			if err := os.Mkdir(directory, 0o755); err != nil {
				return err
			}
			if err := os.CopyFS(directory, bundle.Files); err != nil {
				return errors.Join(err, os.RemoveAll(directory))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&directory, "dir", "", "New directory for the verified files")
	_ = cmd.MarkFlagRequired("dir")
	return cmd
}

func serveHTTP(pin webassets.Package, opts webassets.Options, address string) error {
	ctx, stop := signal.NotifyContext(opts.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts.Context = ctx
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	handler, err := webassets.Serve(pin, opts)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	cancel := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer cancel()
	fmt.Fprintf(opts.Output, "Serving web assets at http://%s\n", listener.Addr())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newServePublishCommand() *cobra.Command {
	var dir, registry, repository string
	cmd := &cobra.Command{
		Use:   "publish <package>",
		Short: "Publish built web assets as an immutable npm package",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			task.SetNoProgress(true)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			pin, err := webassets.Publish(args[0], webassets.PublishOptions{
				Registry: registry, Repository: repository,
				Options: webassets.Options{
					Context: ctx, Directory: dir, Output: cmd.ErrOrStderr(),
					Config: GetDepsConfig(), Installer: newCLIInstaller().GetOptions(),
				},
			})
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(pin)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "dist", "Directory containing the built web assets")
	cmd.Flags().StringVar(&registry, "registry", "", "npm registry URL")
	cmd.Flags().StringVar(&repository, "repository", "", "Repository URL to associate with the npm package")
	_ = cmd.MarkFlagRequired("registry")
	return cmd
}

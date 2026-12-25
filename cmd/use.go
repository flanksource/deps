package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/deps/pkg/projectenv"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func init() {
	rootCmd.AddCommand(newUseCommand())
}

func newUseCommand() *cobra.Command {
	var asJSON, asShell bool
	var only []string
	cmd := &cobra.Command{
		Use:   "use [directory]",
		Short: "Install project dependencies and open a shell",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			directory := "."
			if len(args) == 1 {
				directory = args[0]
			}
			interactive := isTerminal(cmd.InOrStdin()) && isTerminal(cmd.OutOrStdout())
			if !interactive || asJSON || asShell {
				task.SetNoProgress(true)
			}
			result, err := projectenv.Use(cmd.Context(), projectenv.Options{
				Directory: directory, Config: GetDepsConfig(), Installer: newCLIInstaller().GetOptions(), Output: cmd.ErrOrStderr(), Only: only,
			})
			if err != nil {
				return err
			}
			return finishUse(cmd.OutOrStdout(), result, interactive, asJSON, asShell)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Export tool versions and environment changes as JSON")
	cmd.Flags().BoolVar(&asShell, "shell", false, "Export environment changes as Bash or Zsh commands")
	cmd.Flags().StringSliceVar(&only, "only", nil, "Set up only these ecosystems: node, go, java or python")
	cmd.MarkFlagsMutuallyExclusive("json", "shell")
	return cmd
}

func isTerminal(stream any) bool {
	file, ok := stream.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(file.Fd()))
}

func finishUse(out io.Writer, result projectenv.Result, interactive, asJSON, asShell bool) error {
	switch {
	case asShell:
		_, err := io.WriteString(out, shellEnvironment(result.Environment, os.Environ()))
		return err
	case asJSON || !interactive:
		return json.NewEncoder(out).Encode(result)
	default:
		return openProjectShell(result.Environment)
	}
}

func openProjectShell(env projectenv.Environment) error {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	binary, err := exec.LookPath(shell)
	if err != nil {
		return fmt.Errorf("resolve interactive shell %q: %w", shell, err)
	}
	// Replacing deps preserves the terminal process group and the shell's exit status.
	if err := syscall.Exec(binary, []string{binary, "-i"}, env.Apply(os.Environ())); err != nil {
		return fmt.Errorf("open interactive shell %q: %w", binary, err)
	}
	return nil
}

func shellEnvironment(env projectenv.Environment, base []string) string {
	keys := make([]string, 0, len(env.Set))
	for key := range env.Set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var code strings.Builder
	if len(env.PathPrepend) > 0 {
		fmt.Fprintf(&code, "export PATH=%s\n", shellQuote(env.Path(base)))
	}
	for _, key := range env.Unset {
		fmt.Fprintf(&code, "unset %s\n", key)
	}
	for _, key := range keys {
		fmt.Fprintf(&code, "export %s=%s\n", key, shellQuote(env.Set[key]))
	}
	code.WriteString("hash -r\n")
	return code.String()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/flanksource/deps/pkg/webassets"
	"github.com/spf13/cobra"
)

func newServeFingerprintCommand() *cobra.Command {
	var directory string
	cmd := &cobra.Command{
		Use:   "fingerprint",
		Short: "Read build inputs as JSON on stdin and print a web asset cache key",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			decoder := json.NewDecoder(cmd.InOrStdin())
			decoder.DisallowUnknownFields()
			var inputs webassets.BuildInputs
			if err := decoder.Decode(&inputs); err != nil {
				return fmt.Errorf("decode web asset build inputs: %w", err)
			}
			if err := decoder.Decode(new(any)); err != io.EOF {
				return fmt.Errorf("expected one JSON object for web asset build inputs")
			}
			root, err := os.OpenRoot(directory)
			if err != nil {
				return fmt.Errorf("open web asset input directory: %w", err)
			}
			defer func() { _ = root.Close() }()
			key, err := webassets.FingerprintInputs(root.FS(), inputs)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), key)
			return err
		},
	}
	cmd.Flags().StringVar(&directory, "dir", ".", "Directory containing the declared input paths")
	return cmd
}

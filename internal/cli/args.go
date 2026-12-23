// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// NoArgs rejects arguments like cobra.NoArgs, which only reports an unknown
// command. The hint tells the user what to do instead.
func NoArgs(hint string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		switch arg := args[0]; arg {
		case "true", "false":
			return fmt.Errorf("unexpected argument %q; boolean flags need '=' for a value, as in --debug=%s", arg, arg)
		default:
			return fmt.Errorf("unexpected argument %q; %s", arg, hint)
		}
	}
}

// ShowHelp is the RunE of commands that only group subcommands. Cobra checks
// Args only on commands that can run: without a RunE, an unknown subcommand
// prints the help and exits 0.
func ShowHelp(cmd *cobra.Command, args []string) error {
	return cmd.Help()
}

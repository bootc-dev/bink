// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/bootc-dev/bink/internal/cli"
)

func NewNodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Manage cluster nodes",
		Long:  "Manage cluster nodes including adding workers and SSH access",
		Args:  cobra.NoArgs,
		RunE:  cli.ShowHelp,
	}

	cmd.AddCommand(newAddCmd())
	cmd.AddCommand(newJoinCmd())
	cmd.AddCommand(newRemoveCmd())
	cmd.AddCommand(newSSHCmd())
	cmd.AddCommand(newListCmd())

	return cmd
}

// nodeNameArg requires exactly one node name. cobra.ExactArgs(1) would only
// report the number of arguments, and accept an empty name.
func nodeNameArg(cmd *cobra.Command, args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("requires a node name")
	}
	hint := fmt.Sprintf("the node name is already %q, and --cluster-name selects the cluster", args[0])
	return cli.NoArgs(hint)(cmd, args[1:])
}

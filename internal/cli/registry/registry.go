// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"github.com/spf13/cobra"

	"github.com/bootc-dev/bink/internal/cli"
)

func NewRegistryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Manage the local container registry",
		Long:  "Start, stop, and inspect the shared local container registry",
		Args:  cobra.NoArgs,
		RunE:  cli.ShowHelp,
	}

	cmd.AddCommand(newStartCmd())
	cmd.AddCommand(newStopCmd())
	cmd.AddCommand(newInfoCmd())
	cmd.AddCommand(newUpdateCredentialsCmd())

	return cmd
}

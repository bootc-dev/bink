// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"fmt"

	"github.com/bootc-dev/bink/internal/cli"
	"github.com/bootc-dev/bink/internal/dns"
	registrypkg "github.com/bootc-dev/bink/internal/registry"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

func newUpdateCredentialsCmd() *cobra.Command {
	var registryUser string
	var registryPassword string

	cmd := &cobra.Command{
		Use:   "update-credentials",
		Short: "Update the authenticated registry credentials",
		Long:  "Update the credentials for the running authenticated registry without restarting it",
		Args:  cli.NoArgs("use --registry-user, and enter the password when asked"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if registryPassword == "" {
				p, err := readPassword()
				if err != nil {
					return err
				}
				registryPassword = p
			}

			if err := registrypkg.ValidateAuthCredentials(registryUser, registryPassword); err != nil {
				return fmt.Errorf("invalid credentials: %w", err)
			}

			mgr, err := registrypkg.NewManager()
			if err != nil {
				return fmt.Errorf("creating registry manager: %w", err)
			}

			networks, err := mgr.UpdateAuthRegistryCredentials(cmd.Context(), registryUser, registryPassword)
			if err != nil {
				return fmt.Errorf("updating auth registry credentials: %w", err)
			}

			// Only networks where the registry address changed have stale
			// DNS records. Skipping the rest avoids contending for the DNS
			// lock with concurrent operations on other clusters.
			for _, network := range networks {
				dnsMgr, err := dns.NewManager(network)
				if err == nil {
					err = dnsMgr.EnsureRegistryEntries(cmd.Context())
				}
				if err != nil {
					logrus.Warnf("Failed to refresh registry DNS entries for cluster %s: %v", network, err)
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&registryUser, "registry-user", "", "Username for the authenticated registry")
	cmd.Flags().StringVar(&registryPassword, "registry-password", "", "Password for the authenticated registry")
	_ = cmd.MarkFlagRequired("registry-user")

	return cmd
}

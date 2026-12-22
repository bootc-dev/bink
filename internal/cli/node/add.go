// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"context"
	"fmt"
	"strings"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/bootc-dev/bink/internal/cluster"
	"github.com/bootc-dev/bink/internal/config"
	"github.com/bootc-dev/bink/internal/dns"
	"github.com/bootc-dev/bink/internal/haproxy"
	"github.com/bootc-dev/bink/internal/node"
	"github.com/bootc-dev/bink/internal/podman"
)

type addOptions struct {
	nodeImage            string
	role                 string
	memory               int
	maxMemory            int
	hostNetworkPopulator bool
	labelFlags           []string
	targetImgRef         string
	bootFirmware         string
}

func newAddCmd() *cobra.Command {
	opts := &addOptions{}

	cmd := &cobra.Command{
		Use:   "add <node-name>",
		Short: "Add a node to the cluster",
		Long:  "Create a new node (worker or control-plane) and join it to the Kubernetes cluster",
		Example: `  # Add a worker node
  bink node add node2

  # Add a worker node with more memory
  bink node add node2 --memory 4096

  # Add a control-plane node
  bink node add node2 --role control-plane`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			labels, err := parseLabels(opts.labelFlags)
			if err != nil {
				return err
			}
			logger := logrus.New()
			return runAdd(cmd.Context(), args[0], opts, labels, logger)
		},
	}

	cmd.Flags().StringVar(&opts.nodeImage, "node-image", config.DefaultNodeImage, "Container image containing base VM images")
	cmd.Flags().StringVarP(&opts.role, "role", "r", "worker", "Node role: worker or control-plane")
	cmd.Flags().IntVar(&opts.memory, "memory", 0, "VM memory in MB (0 = use role default: 1900 for control-plane, 768 for worker; 2000 for control-plane on composefs images)")
	cmd.Flags().IntVar(&opts.maxMemory, "max-memory", 0, "VM max memory in MB for balloon (0 = use role default: 4096 for control-plane, 2048 for worker)")
	cmd.Flags().BoolVar(&opts.hostNetworkPopulator, "host-network-populator", false, "Use host networking for the image populator container (fixes DNS in nested podman)")
	cmd.Flags().StringArrayVarP(&opts.labelFlags, "label", "l", nil, "Node label in key=value format (can be specified multiple times)")
	cmd.Flags().StringVar(&opts.targetImgRef, "target-imgref", "", "Override the bootc image reference tracked by the VM (e.g., registry.cluster.local:5000/node:latest)")
	cmd.Flags().StringVar(&opts.bootFirmware, "boot-firmware", "", "Boot firmware for the VM (uefi or bios, default: bios, or uefi for composefs images)")

	cmd.RegisterFlagCompletionFunc("role", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"worker", "control-plane"}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func parseLabels(labelFlags []string) (map[string]string, error) {
	labels := make(map[string]string, len(labelFlags))
	for _, l := range labelFlags {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid label %q: must be in key=value format", l)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" {
			return nil, fmt.Errorf("invalid label %q: key must not be empty", l)
		}
		if _, exists := labels[k]; exists {
			return nil, fmt.Errorf("duplicate label key %q", k)
		}
		labels[k] = v
	}
	return labels, nil
}

func runAdd(ctx context.Context, nodeName string, opts *addOptions, labels map[string]string, logger *logrus.Logger) error {
	var isControlPlane bool
	switch opts.role {
	case "worker":
		isControlPlane = false
	case "control-plane":
		isControlPlane = true
	default:
		return fmt.Errorf("invalid role %q: must be either 'worker' or 'control-plane'", opts.role)
	}

	logger.Infof("=== Creating %s node %s ===", opts.role, nodeName)
	logger.Info("")

	clusterName := viper.GetString("cluster.name")

	podmanClient, err := podman.NewClient()
	if err != nil {
		return fmt.Errorf("creating podman client: %w", err)
	}
	if err := podmanClient.EnsureImage(ctx, config.DefaultClusterImage); err != nil {
		return fmt.Errorf("ensuring cluster image: %w", err)
	}

	// Step 1: Create the new node
	logger.Infof("Step 1: Creating %s node...", opts.role)
	logger.Infof("Node image: %s", opts.nodeImage)

	// Collect IPs of existing nodes to avoid collisions
	existingContainers, err := podmanClient.ContainerList(ctx, config.LabelFilter(config.LabelClusterName, clusterName))
	if err != nil {
		return fmt.Errorf("listing existing nodes: %w", err)
	}
	var usedIPs []string
	for _, ctr := range existingContainers {
		ip, err := podmanClient.ContainerInspect(ctx, ctr, config.LabelInspectFormat(config.LabelClusterIP))
		if err == nil && ip != "" {
			usedIPs = append(usedIPs, ip)
		}
	}

	// Auto-detect the control-plane node name from container labels
	controlPlane, err := findControlPlaneNode(ctx, podmanClient, clusterName, "")
	if err != nil {
		return fmt.Errorf("auto-detecting control-plane node: %w", err)
	}

	// Ensure images volume exists for this node image version
	logger.Infof("Step 0: Ensuring cluster images volume...")
	clusterMgr := cluster.New(cluster.Config{
		Name:                 clusterName,
		ControlPlane:         controlPlane,
		HostNetworkPopulator: opts.hostNetworkPopulator,
		Logger:               logger,
	})

	clusterImagesVolume, err := clusterMgr.EnsureImagesVolume(ctx, opts.nodeImage)
	if err != nil {
		return fmt.Errorf("ensuring images volume: %w", err)
	}
	logger.Info("")

	// Discover DNS container IP for cloud-init config
	dnsMgr, err := dns.NewManager(clusterName)
	if err != nil {
		return fmt.Errorf("creating DNS manager: %w", err)
	}
	dnsIP, err := dnsMgr.EnsureContainer(ctx)
	if err != nil {
		return fmt.Errorf("ensuring DNS container: %w", err)
	}
	if err := dnsMgr.EnsureRegistryEntries(ctx); err != nil {
		return fmt.Errorf("ensuring registry DNS entries: %w", err)
	}

	backend, err := cluster.GetBootcBackendFromImage(ctx, podmanClient, opts.nodeImage)
	if err != nil {
		return fmt.Errorf("getting bootc backend: %w", err)
	}
	if backend != "" {
		logger.Infof("Bootc backend: %s", backend)
	}

	nodeOpts := []node.NodeOption{
		node.WithBootcBackend(backend),
		node.WithNodeImage(opts.nodeImage),
		node.WithClusterName(clusterName),
		node.WithMemory(opts.memory),
		node.WithMaxMemory(opts.maxMemory),
		node.WithUsedIPs(usedIPs),
		node.WithDNSIP(dnsIP),
		node.WithClusterImagesVolume(clusterImagesVolume),
		node.WithTargetImgRef(opts.targetImgRef),
		node.WithBootFirmware(opts.bootFirmware),
	}
	if isControlPlane {
		nodeOpts = append(nodeOpts, node.WithAPIPort(-1))
	}

	newNode, err := node.New(nodeName, isControlPlane, nodeOpts...)
	if err != nil {
		return fmt.Errorf("creating node: %w", err)
	}

	exists, err := newNode.Exists(ctx)
	if err != nil {
		return fmt.Errorf("checking if node exists: %w", err)
	}

	if exists {
		return fmt.Errorf("node %s already exists", nodeName)
	}

	if err := newNode.Create(ctx); err != nil {
		return fmt.Errorf("creating node: %w", err)
	}
	logger.Info("")

	// Step 2: Add DNS entry
	logger.Info("Step 2: Adding DNS entry...")
	if err := dnsMgr.AddEntry(ctx, nodeName); err != nil {
		return fmt.Errorf("adding DNS entry: %w", err)
	}
	logger.Info("")

	// Step 3: Join to cluster
	logger.Info("Step 3: Joining node to cluster...")

	if err := clusterMgr.Join(ctx, cluster.JoinOptions{
		NodeName:       nodeName,
		ControlPlane:   controlPlane,
		IsControlPlane: isControlPlane,
		NodeClusterIP:  newNode.ClusterIP,
		Labels:         labels,
	}); err != nil {
		return fmt.Errorf("joining node to cluster: %w", err)
	}

	// Step 4: Update HAProxy if adding a control-plane node
	if isControlPlane {
		logger.Info("")
		logger.Info("Step 4: Updating HAProxy load balancer...")
		haproxyMgr, err := haproxy.NewManager(clusterName)
		if err != nil {
			return fmt.Errorf("creating haproxy manager: %w", err)
		}
		if err := haproxyMgr.UpdateConfig(ctx); err != nil {
			logger.Warnf("Failed to update HAProxy (non-fatal): %v", err)
		}
	}

	return nil
}

// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"fmt"

	"github.com/bootc-dev/bink/internal/cli"
	"github.com/bootc-dev/bink/internal/cli/api"
	"github.com/bootc-dev/bink/internal/cluster"
	"github.com/bootc-dev/bink/internal/config"
	"github.com/bootc-dev/bink/internal/dns"
	"github.com/bootc-dev/bink/internal/haproxy"
	"github.com/bootc-dev/bink/internal/network"
	"github.com/bootc-dev/bink/internal/node"
	"github.com/bootc-dev/bink/internal/podman"
	"github.com/bootc-dev/bink/internal/registry"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

type startOptions struct {
	nodeName             string
	nodeImage            string
	apiPort              int
	memory               int
	maxMemory            int
	exposePath           string
	hostNetworkPopulator bool
	targetImgRef         string
	registryUser         string
	registryPassword     string
	bootFirmware         string
}

func newStartCmd() *cobra.Command {
	opts := &startOptions{}

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start a new Kubernetes cluster",
		Long:  "Create network, control plane node, and initialize Kubernetes cluster with kubeadm",
		Example: `  # Start a cluster with default settings
  bink cluster start

  # Start a named cluster with auto-assigned API port
  bink cluster start --cluster-name dev --api-port 0

  # Start a cluster with more memory and auto-expose the API
  bink cluster start --memory 4096 --expose ./kubeconfig`,
		Args: cli.NoArgs("use --cluster-name to name the cluster"),
		RunE: func(cmd *cobra.Command, args []string) error {
			logger := logrus.New()
			return runStart(cmd.Context(), logger, opts)
		},
	}

	cmd.Flags().StringVar(&opts.nodeName, "node-name", "node1", "Name for the control plane node")
	cmd.Flags().StringVar(&opts.nodeImage, "node-image", config.DefaultNodeImage, "Container image containing base VM images")
	cmd.Flags().IntVar(&opts.apiPort, "api-port", 0, "API server port to expose (0 = auto-assign random port)")
	cmd.Flags().IntVar(&opts.memory, "memory", 0, "VM memory in MB (0 = use role default: 1900 for control-plane, 768 for worker; 2000 for control-plane on composefs images)")
	cmd.Flags().IntVar(&opts.maxMemory, "max-memory", 0, "VM max memory in MB for balloon (0 = use role default: 4096 for control-plane, 2048 for worker)")
	cmd.Flags().StringVar(&opts.exposePath, "expose", "", "Expose API and save kubeconfig to PATH after cluster is up")
	cmd.Flags().BoolVar(&opts.hostNetworkPopulator, "host-network-populator", false, "Use host networking for the image populator container (fixes DNS in nested podman)")
	cmd.Flags().StringVar(&opts.targetImgRef, "target-imgref", "", "Override the bootc image reference tracked by the VM (e.g., registry.cluster.local:5000/node:latest)")
	cmd.Flags().StringVar(&opts.registryUser, "registry-user", "", "Username for the authenticated registry")
	cmd.Flags().StringVar(&opts.registryPassword, "registry-password", "", "Password for the authenticated registry")
	cmd.Flags().StringVar(&opts.bootFirmware, "boot-firmware", "", "Boot firmware for the VM (uefi or bios, default: bios, or uefi for composefs images)")

	return cmd
}

func runStart(ctx context.Context, logger *logrus.Logger, opts *startOptions) error {
	authRegistryRequested, err := registry.AuthRegistryRequested(opts.registryUser, opts.registryPassword)
	if err != nil {
		return fmt.Errorf("invalid auth registry credentials: %w", err)
	}

	logger.Info("=== Creating Kubernetes cluster ===")
	logger.Info("")

	clusterName := viper.GetString("cluster.name")

	logger.Info("Step 1: Creating cluster network...")
	netMgr, err := network.NewManager()
	if err != nil {
		return fmt.Errorf("creating network manager: %w", err)
	}
	if err := netMgr.EnsureClusterNetwork(ctx, clusterName); err != nil {
		return fmt.Errorf("ensuring cluster network: %w", err)
	}
	logger.Info("")

	logger.Info("Step 2: Ensuring local registry...")
	registryMgr, err := registry.NewManager()
	if err != nil {
		return fmt.Errorf("creating registry manager: %w", err)
	}
	if err := registryMgr.EnsureRegistry(ctx); err != nil {
		return fmt.Errorf("ensuring registry: %w", err)
	}
	if authRegistryRequested {
		if err := registryMgr.EnsureAuthRegistry(ctx, opts.registryUser, opts.registryPassword); err != nil {
			return fmt.Errorf("ensuring auth registry: %w", err)
		}
	}
	logger.Info("")

	logger.Info("Step 3: Ensuring DNS container...")
	dnsMgr, err := dns.NewManager(clusterName)
	if err != nil {
		return fmt.Errorf("creating DNS manager: %w", err)
	}
	dnsIP, err := dnsMgr.EnsureContainer(ctx)
	if err != nil {
		return fmt.Errorf("ensuring DNS container: %w", err)
	}
	logger.Infof("DNS server running at %s:53", dnsIP)
	if err := dnsMgr.EnsureRegistryEntries(ctx); err != nil {
		return fmt.Errorf("ensuring registry DNS entries: %w", err)
	}
	logger.Info("")

	logger.Info("Step 4: Ensuring required images...")
	podmanClient, err := podman.NewClient()
	if err != nil {
		return fmt.Errorf("creating podman client: %w", err)
	}
	if err := podmanClient.EnsureImage(ctx, config.DefaultClusterImage); err != nil {
		return fmt.Errorf("ensuring cluster image: %w", err)
	}
	if err := podmanClient.EnsureImage(ctx, opts.nodeImage); err != nil {
		return fmt.Errorf("ensuring node image: %w", err)
	}
	logger.Info("")

	logger.Info("Step 5: Preparing cluster images volume...")
	clusterMgr := cluster.New(cluster.Config{
		Name:                 clusterName,
		ControlPlane:         opts.nodeName,
		HostNetworkPopulator: opts.hostNetworkPopulator,
		Logger:               logger,
	})

	clusterImagesVolume, err := clusterMgr.EnsureImagesVolume(ctx, opts.nodeImage)
	if err != nil {
		return fmt.Errorf("ensuring images volume: %w", err)
	}
	logger.Info("")

	logger.Infof("Step 6: Creating control plane node (%s)...", opts.nodeName)
	logger.Infof("Node image: %s", opts.nodeImage)

	backend, err := cluster.GetBootcBackendFromImage(ctx, podmanClient, opts.nodeImage)
	if err != nil {
		return fmt.Errorf("getting bootc backend: %w", err)
	}
	if backend != "" {
		logger.Infof("Bootc backend: %s", backend)
	}

	// Convert 0 to -1 for auto-assign (to distinguish from unset)
	apiPort := opts.apiPort
	if apiPort == 0 {
		apiPort = -1
	}

	controlPlane, err := node.New(opts.nodeName, true,
		node.WithBootcBackend(backend),
		node.WithNodeImage(opts.nodeImage),
		node.WithClusterName(clusterName),
		node.WithAPIPort(apiPort),
		node.WithMemory(opts.memory),
		node.WithMaxMemory(opts.maxMemory),
		node.WithDNSIP(dnsIP),
		node.WithClusterImagesVolume(clusterImagesVolume),
		node.WithTargetImgRef(opts.targetImgRef),
		node.WithBootFirmware(opts.bootFirmware),
	)
	if err != nil {
		return fmt.Errorf("creating node: %w", err)
	}

	exists, err := controlPlane.Exists(ctx)
	if err != nil {
		return fmt.Errorf("checking if node exists: %w", err)
	}

	if exists {
		return fmt.Errorf("%s already exists. Run 'bink cluster stop' first", opts.nodeName)
	}

	if err := controlPlane.Create(ctx); err != nil {
		return fmt.Errorf("creating control plane node: %w", err)
	}

	logger.Infof("Adding %s DNS entry...", opts.nodeName)
	if err := dnsMgr.AddEntry(ctx, opts.nodeName); err != nil {
		return fmt.Errorf("adding %s DNS entry: %w", opts.nodeName, err)
	}
	logger.Info("")

	logger.Info("Step 7: Initializing Kubernetes cluster...")

	if err := clusterMgr.Init(ctx, cluster.InitOptions{
		NodeName: opts.nodeName,
	}); err != nil {
		return fmt.Errorf("initializing cluster: %w", err)
	}

	logger.Info("")

	logger.Info("Step 8: Creating HAProxy load balancer...")
	haproxyMgr, err := haproxy.NewManager(clusterName)
	if err != nil {
		return fmt.Errorf("creating haproxy manager: %w", err)
	}
	// Use auto-assigned port (0) for HAProxy — the user-specified apiPort is for the node
	if err := haproxyMgr.EnsureHAProxy(ctx, 0); err != nil {
		return fmt.Errorf("creating HAProxy load balancer: %w", err)
	}
	if err := haproxyMgr.WaitForHealthy(ctx); err != nil {
		return fmt.Errorf("waiting for HAProxy: %w", err)
	}
	logger.Info("")

	logger.Info("✅ Cluster created successfully!")
	logger.Info("")
	logger.Info("Local registry:")
	logger.Infof("  Push:  podman push --tls-verify=false localhost:%d/<image>:<tag>", config.RegistryPort)
	logger.Infof("  Pull (in-cluster): %s.%s:%d/<image>:<tag>", config.RegistryHostname, config.ClusterDomain, config.RegistryPort)
	logger.Info("")
	if authRegistryRequested {
		logger.Info("Auth registry (pull with credentials):")
		logger.Infof("  Pull (in-cluster): %s.%s:%d/<image>:<tag>", config.AuthRegistryHostname, config.ClusterDomain, config.AuthRegistryPort)
		logger.Info("")
	}

	if opts.exposePath != "" {
		logger.Info("Step 9: Exposing API server...")
		if err := api.RunExpose(ctx, logger, "", opts.exposePath); err != nil {
			return fmt.Errorf("exposing API: %w", err)
		}
	} else {
		logger.Info("Next steps:")
		logger.Infof("  eval \"$(bink api expose)\"")
		logger.Info("  kubectl get nodes")
	}
	logger.Info("")
	logger.Info("To add worker nodes:")
	logger.Info("  bink node add node2")

	return nil
}

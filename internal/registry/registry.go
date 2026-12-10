// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/bootc-dev/bink/internal/config"
	"github.com/bootc-dev/bink/internal/podman"
	"github.com/sirupsen/logrus"
	nettypes "go.podman.io/common/libnetwork/types"
	"go.podman.io/podman/v6/libpod/define"
	"go.podman.io/podman/v6/pkg/errorhandling"
	"go.podman.io/podman/v6/pkg/specgen"
	"golang.org/x/crypto/bcrypt"
)

const authHtpasswdEnv = "BINK_AUTH_HTPASSWD"

type Manager struct {
	podman *podman.Client
}

func NewManager() (*Manager, error) {
	client, err := podman.NewClient()
	if err != nil {
		return nil, fmt.Errorf("creating podman client: %w", err)
	}
	return &Manager{podman: client}, nil
}

func (m *Manager) EnsureRegistry(ctx context.Context) error {
	logrus.Info("Ensuring local registry is running")

	if err := m.podman.EnsureImage(ctx, config.RegistryImage); err != nil {
		return fmt.Errorf("ensuring registry image: %w", err)
	}

	if err := m.podman.VolumeCreate(ctx, config.RegistryVolume, nil); err != nil {
		return fmt.Errorf("creating registry volume: %w", err)
	}

	exists, err := m.podman.ContainerExists(ctx, config.RegistryContainerName)
	if err != nil {
		return fmt.Errorf("checking registry container: %w", err)
	}

	ensure := func(ctx context.Context) error {
		return m.ensureExistingContainer(ctx, config.RegistryContainerName, "Registry")
	}

	if exists {
		return ensure(ctx)
	}

	if err := m.createContainer(ctx); err != nil {
		return m.recoverFromConcurrentCreate(ctx, config.RegistryContainerName, err, ensure)
	}

	logrus.Infof("Registry running at %s:%d (host: localhost:%d)",
		config.RegistryStaticIP, config.RegistryPort, config.RegistryPort)
	return nil
}

func (m *Manager) createContainer(ctx context.Context) error {
	opts := &podman.ContainerCreateOptions{
		Name:  config.RegistryContainerName,
		Image: config.RegistryImage,
		NetworkOptions: map[string]nettypes.PerNetworkOptions{
			config.DefaultNetworkName: {
				StaticIPs: []net.IP{net.ParseIP(config.RegistryStaticIP)},
			},
		},
		PortMappings: []nettypes.PortMapping{
			{
				HostPort:      uint16(config.RegistryPort),
				ContainerPort: uint16(config.RegistryPort),
				Protocol:      "tcp",
			},
		},
		Volumes: []*specgen.NamedVolume{
			{
				Name:    config.RegistryVolume,
				Dest:    "/var/lib/registry",
				Options: []string{"z"},
			},
		},
		Environment: map[string]string{
			"REGISTRY_HTTP_SECRET": config.RegistryHTTPSecret,
		},
		Labels: map[string]string{
			config.LabelComponent: "registry",
		},
	}

	_, err := m.podman.ContainerCreate(ctx, opts)
	if err != nil {
		return fmt.Errorf("creating registry container: %w", err)
	}
	return nil
}

// ensureExistingContainer starts a registry container that already exists, using label
// for user-facing log and error messages.
func (m *Manager) ensureExistingContainer(ctx context.Context, name, label string) error {
	status, err := m.podman.ContainerStatus(ctx, name)
	if err != nil {
		return fmt.Errorf("checking %s status: %w", strings.ToLower(label), err)
	}
	if status == define.ContainerStateRunning.String() {
		logrus.Infof("%s already running", label)
		return nil
	}

	logrus.Infof("%s container is %s, starting it", label, status)
	if err := m.podman.ContainerStart(ctx, name); err != nil {
		if s, e := m.podman.ContainerStatus(ctx, name); e == nil && s == define.ContainerStateRunning.String() {
			logrus.Infof("%s already running", label)
			return nil
		}
		return fmt.Errorf("starting %s: %w", strings.ToLower(label), err)
	}
	logrus.Infof("%s started", label)
	return nil
}

func (m *Manager) StopRegistry(ctx context.Context) error {
	exists, err := m.podman.ContainerExists(ctx, config.RegistryContainerName)
	if err != nil {
		return fmt.Errorf("checking registry container: %w", err)
	}

	if exists {
		logrus.Info("Stopping registry container")
		if err := m.podman.ContainerStop(ctx, config.RegistryContainerName); err != nil && !isPodmanNotFound(err) {
			logrus.Warnf("Failed to stop registry: %v", err)
		}

		if err := m.podman.ContainerRemove(ctx, config.RegistryContainerName, true); err != nil && !isPodmanNotFound(err) {
			return fmt.Errorf("removing registry container: %w", err)
		}
	} else {
		logrus.Info("Registry container not found")
	}

	volumeExists, err := m.podman.VolumeExists(ctx, config.RegistryVolume)
	if err != nil {
		return fmt.Errorf("checking registry volume: %w", err)
	}
	if volumeExists {
		if err := m.podman.VolumeRemove(ctx, config.RegistryVolume); err != nil && !isPodmanNotFound(err) {
			return fmt.Errorf("removing registry volume: %w", err)
		}
	} else {
		logrus.Info("Registry volume not found")
	}

	logrus.Info("Registry stopped and removed")
	return nil
}

type RegistryStatus struct {
	Running  bool
	IP       string
	HostPort int
	PushURL  string
	PullURL  string
}

func (m *Manager) RegistryInfo(ctx context.Context) (*RegistryStatus, error) {
	info := &RegistryStatus{
		IP:       config.RegistryStaticIP,
		HostPort: config.RegistryPort,
		PushURL:  fmt.Sprintf("localhost:%d", config.RegistryPort),
		PullURL:  fmt.Sprintf("%s.%s:%d", config.RegistryHostname, config.ClusterDomain, config.RegistryPort),
	}

	exists, err := m.podman.ContainerExists(ctx, config.RegistryContainerName)
	if err != nil {
		return info, fmt.Errorf("checking registry container: %w", err)
	}

	if !exists {
		return info, nil
	}

	status, err := m.podman.ContainerStatus(ctx, config.RegistryContainerName)
	if err != nil {
		return info, fmt.Errorf("checking registry status: %w", err)
	}

	info.Running = status == define.ContainerStateRunning.String()
	return info, nil
}

// EnsureAuthRegistry starts (or creates) the authenticated registry. Credentials are not
// stored anywhere inspectable, so they cannot be compared against an already-running
// container: to change them, use UpdateAuthRegistryCredentials.
func (m *Manager) EnsureAuthRegistry(ctx context.Context, username, password string) error {
	logrus.Info("Ensuring authenticated registry is running")
	if err := ValidateAuthCredentials(username, password); err != nil {
		return err
	}

	if err := m.podman.EnsureImage(ctx, config.RegistryImage); err != nil {
		return fmt.Errorf("ensuring registry image: %w", err)
	}

	if err := m.podman.VolumeCreate(ctx, config.RegistryVolume, nil); err != nil {
		return fmt.Errorf("creating registry volume: %w", err)
	}

	exists, err := m.podman.ContainerExists(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return fmt.Errorf("checking auth registry container: %w", err)
	}

	ensure := func(ctx context.Context) error {
		return m.ensureExistingContainer(ctx, config.AuthRegistryContainerName, "Authenticated registry")
	}

	if exists {
		return ensure(ctx)
	}

	if err := m.createAuthContainer(ctx, username, password); err != nil {
		return m.recoverFromConcurrentCreate(ctx, config.AuthRegistryContainerName, err, ensure)
	}

	logrus.Infof("Authenticated registry running at %s:%d (host: localhost:%d)",
		config.AuthRegistryStaticIP, config.AuthRegistryPort, config.AuthRegistryPort)
	return nil
}

func (m *Manager) createAuthContainer(ctx context.Context, username, password string) error {
	htpasswdEntry, err := generateHtpasswd(username, password)
	if err != nil {
		return fmt.Errorf("generating htpasswd: %w", err)
	}

	opts := &podman.ContainerCreateOptions{
		Name:  config.AuthRegistryContainerName,
		Image: config.RegistryImage,
		Entrypoint: []string{"/bin/sh", "-c",
			`mkdir -p /auth && printf '%s\n' "$` + authHtpasswdEnv + `" > /auth/htpasswd && exec /entrypoint.sh /etc/docker/registry/config.yml`,
		},
		NetworkOptions: map[string]nettypes.PerNetworkOptions{
			config.DefaultNetworkName: {
				StaticIPs: []net.IP{net.ParseIP(config.AuthRegistryStaticIP)},
			},
		},
		PortMappings: []nettypes.PortMapping{
			{
				HostPort:      uint16(config.AuthRegistryPort),
				ContainerPort: uint16(config.AuthRegistryPort),
				Protocol:      "tcp",
			},
		},
		Volumes: []*specgen.NamedVolume{
			{
				Name:    config.RegistryVolume,
				Dest:    "/var/lib/registry",
				Options: []string{"ro", "z"},
			},
		},
		Environment: map[string]string{
			authHtpasswdEnv:                htpasswdEntry,
			"REGISTRY_HTTP_ADDR":           fmt.Sprintf("0.0.0.0:%d", config.AuthRegistryPort),
			"REGISTRY_AUTH":                "htpasswd",
			"REGISTRY_AUTH_HTPASSWD_REALM": "Registry Realm",
			"REGISTRY_AUTH_HTPASSWD_PATH":  "/auth/htpasswd",
			"REGISTRY_HTTP_SECRET":         config.RegistryHTTPSecret,
		},
		Labels: map[string]string{
			config.LabelComponent: "auth-registry",
		},
	}

	_, err = m.podman.ContainerCreate(ctx, opts)
	if err != nil {
		return fmt.Errorf("creating auth registry container: %w", err)
	}
	return nil
}

// UpdateAuthRegistryCredentials recreates the auth registry with new
// credentials and reattaches it to the cluster networks it was on. It returns
// those networks so callers can refresh the cluster DNS records, since the
// address may change if the previous one could not be preserved.
func (m *Manager) UpdateAuthRegistryCredentials(ctx context.Context, username, password string) ([]string, error) {
	if err := ValidateAuthCredentials(username, password); err != nil {
		return nil, err
	}

	exists, err := m.podman.ContainerExists(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return nil, fmt.Errorf("checking auth registry container: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("auth registry container %q does not exist", config.AuthRegistryContainerName)
	}

	// An exited container stays attached to its networks without an address,
	// so the membership is kept even when the IP is empty.
	attached, err := m.podman.ContainerNetworkIPs(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return nil, fmt.Errorf("inspecting auth registry networks: %w", err)
	}

	if err := m.StopAuthRegistry(ctx); err != nil {
		return nil, fmt.Errorf("stopping auth registry for credential update: %w", err)
	}

	if err := m.EnsureAuthRegistry(ctx, username, password); err != nil {
		return nil, fmt.Errorf("restarting auth registry with new credentials: %w", err)
	}

	// The recreated container only joins the default network. Reattach it to
	// the cluster networks, keeping the addresses the cluster DNS points at.
	var reattached []string
	for networkName, ip := range attached {
		if networkName == config.DefaultNetworkName {
			continue
		}
		preferred := net.ParseIP(ip).To4()
		if preferred == nil {
			preferred, err = m.defaultRegistryIP(ctx, config.AuthRegistryContainerName, networkName)
			if err != nil {
				return nil, err
			}
		}
		if _, err := m.connectContainer(ctx, config.AuthRegistryContainerName, networkName, preferred); err != nil {
			return nil, fmt.Errorf("reconnecting auth registry to network %s: %w", networkName, err)
		}
		reattached = append(reattached, networkName)
	}
	sort.Strings(reattached)

	logrus.Infof("Auth registry credentials updated for user %q", username)
	return reattached, nil
}

// defaultRegistryIP returns the address ConnectToNetwork would prefer for a
// registry container on networkName, or nil if none can be derived.
func (m *Manager) defaultRegistryIP(ctx context.Context, container, networkName string) (net.IP, error) {
	subnet, err := m.podman.NetworkInspect(ctx, networkName, "{{range .Subnets}}{{.Subnet}}{{end}}")
	if err != nil {
		return nil, fmt.Errorf("inspecting network %s: %w", networkName, err)
	}
	for i, ep := range registryEndpoints() {
		if ep.container == container {
			return preferredRegistryIP(subnet, i), nil
		}
	}
	return nil, nil
}

func (m *Manager) StopAuthRegistry(ctx context.Context) error {
	exists, err := m.podman.ContainerExists(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return fmt.Errorf("checking auth registry container: %w", err)
	}

	if !exists {
		logrus.Info("Auth registry container not found")
		return nil
	}

	logrus.Info("Stopping auth registry container")
	if err := m.podman.ContainerStop(ctx, config.AuthRegistryContainerName); err != nil && !isPodmanNotFound(err) {
		logrus.Warnf("Failed to stop auth registry: %v", err)
	}

	if err := m.podman.ContainerRemove(ctx, config.AuthRegistryContainerName, true); err != nil && !isPodmanNotFound(err) {
		return fmt.Errorf("removing auth registry container: %w", err)
	}

	logrus.Info("Auth registry stopped and removed")
	return nil
}

type AuthRegistryStatus struct {
	Running  bool
	IP       string
	HostPort int
	PullURL  string
}

func (m *Manager) AuthRegistryInfo(ctx context.Context) (*AuthRegistryStatus, error) {
	info := &AuthRegistryStatus{
		IP:       config.AuthRegistryStaticIP,
		HostPort: config.AuthRegistryPort,
		PullURL:  fmt.Sprintf("%s.%s:%d", config.AuthRegistryHostname, config.ClusterDomain, config.AuthRegistryPort),
	}

	exists, err := m.podman.ContainerExists(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return info, fmt.Errorf("checking auth registry container: %w", err)
	}

	if !exists {
		return info, nil
	}

	status, err := m.podman.ContainerStatus(ctx, config.AuthRegistryContainerName)
	if err != nil {
		return info, fmt.Errorf("checking auth registry status: %w", err)
	}

	info.Running = status == define.ContainerStateRunning.String()
	return info, nil
}

// HostEntry maps a registry hostname to the address it is reachable at on a
// specific network.
type HostEntry struct {
	Hostname string
	IP       string
}

type registryEndpoint struct {
	container string
	hostname  string
}

func registryEndpoints() []registryEndpoint {
	return []registryEndpoint{
		{container: config.RegistryContainerName, hostname: config.RegistryHostname},
		{container: config.AuthRegistryContainerName, hostname: config.AuthRegistryHostname},
	}
}

// ConnectToNetwork attaches every existing registry container to networkName
// and returns the address of each registry on that network.
//
// Netavark 2.x isolates bridge networks from each other by default, so nodes on
// a per-cluster network cannot reach the registries' addresses on the default
// network. Attaching the registries directly avoids cross-network traffic.
func (m *Manager) ConnectToNetwork(ctx context.Context, networkName string) ([]HostEntry, error) {
	subnet, err := m.podman.NetworkInspect(ctx, networkName, "{{range .Subnets}}{{.Subnet}}{{end}}")
	if err != nil {
		return nil, fmt.Errorf("inspecting network %s: %w", networkName, err)
	}

	var entries []HostEntry
	for i, ep := range registryEndpoints() {
		exists, err := m.podman.ContainerExists(ctx, ep.container)
		if err != nil {
			return nil, fmt.Errorf("checking %s: %w", ep.container, err)
		}
		if !exists {
			continue
		}
		status, err := m.podman.ContainerStatus(ctx, ep.container)
		if err != nil {
			return nil, fmt.Errorf("checking %s status: %w", ep.container, err)
		}
		if status != define.ContainerStateRunning.String() {
			logrus.Warnf("%s is %s, not connecting it to network %s", ep.container, status, networkName)
			continue
		}

		ip, err := m.connectContainer(ctx, ep.container, networkName, preferredRegistryIP(subnet, i))
		if err != nil {
			return nil, err
		}
		entries = append(entries, HostEntry{Hostname: ep.hostname, IP: ip})
	}
	return entries, nil
}

func (m *Manager) connectContainer(ctx context.Context, container, networkName string, preferred net.IP) (string, error) {
	ip, err := m.podman.ContainerNetworkIP(ctx, container, networkName)
	if err != nil {
		return "", fmt.Errorf("inspecting %s: %w", container, err)
	}
	if ip != "" {
		return ip, nil
	}

	logrus.Infof("Connecting %s to network %s", container, networkName)
	connectErr := m.podman.NetworkConnect(ctx, networkName, container, preferred)
	if connectErr != nil && preferred != nil {
		logrus.Warnf("Failed to connect %s with address %s, retrying with a dynamic address: %v",
			container, preferred, connectErr)
		connectErr = m.podman.NetworkConnect(ctx, networkName, container, nil)
	}

	// A concurrent bink invocation may have connected the container already.
	ip, err = m.podman.ContainerNetworkIP(ctx, container, networkName)
	if err != nil {
		return "", fmt.Errorf("inspecting %s: %w", container, err)
	}
	if ip == "" {
		if connectErr != nil {
			return "", connectErr
		}
		return "", fmt.Errorf("%s has no address on network %s", container, networkName)
	}
	return ip, nil
}

// DisconnectFromNetwork detaches every existing registry container from
// networkName so the network can be removed.
func (m *Manager) DisconnectFromNetwork(ctx context.Context, networkName string) error {
	if networkName == config.DefaultNetworkName {
		return nil
	}

	var errs []error
	for _, ep := range registryEndpoints() {
		exists, err := m.podman.ContainerExists(ctx, ep.container)
		if err != nil {
			errs = append(errs, fmt.Errorf("checking %s: %w", ep.container, err))
			continue
		}
		if !exists {
			continue
		}
		attached, err := m.podman.ContainerOnNetwork(ctx, ep.container, networkName)
		if err != nil {
			errs = append(errs, fmt.Errorf("inspecting %s: %w", ep.container, err))
			continue
		}
		if !attached {
			continue
		}
		logrus.Infof("Disconnecting %s from network %s", ep.container, networkName)
		if err := m.podman.NetworkDisconnect(ctx, networkName, ep.container); err != nil && !isPodmanNotFound(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// preferredRegistryIP picks a stable address for a registry near the top of an
// IPv4 subnet, away from podman's sequential allocations at the bottom. The
// index selects the slot counting down from the last usable address. It
// returns nil when no suitable address exists.
func preferredRegistryIP(subnet string, index int) net.IP {
	_, ipnet, err := net.ParseCIDR(subnet)
	if err != nil {
		return nil
	}
	base := ipnet.IP.To4()
	if base == nil {
		return nil
	}
	ones, bits := ipnet.Mask.Size()
	hostBits := bits - ones
	// Require room for network, gateway, broadcast and some dynamic addresses.
	if hostBits < 4 || hostBits > 31 {
		return nil
	}
	size := uint64(1) << hostBits
	if index < 0 || uint64(index) > size/2-2 {
		return nil
	}
	offset := size - 2 - uint64(index)

	n := uint64(base[0])<<24 | uint64(base[1])<<16 | uint64(base[2])<<8 | uint64(base[3])
	n += offset
	return net.IPv4(byte(n>>24), byte(n>>16), byte(n>>8), byte(n)).To4()
}

func isPodmanNotFound(err error) bool {
	var podmanErr *errorhandling.ErrorModel
	return errors.As(err, &podmanErr) && podmanErr.ResponseCode == http.StatusNotFound
}

// recoverFromConcurrentCreate handles parallel EnsureRegistry/EnsureAuthRegistry calls
// where two processes both attempt to create the same named container.
func (m *Manager) recoverFromConcurrentCreate(ctx context.Context, name string, createErr error, ensure func(context.Context) error) error {
	var isConcurrent bool
	if isContainerAlreadyExists(createErr) {
		isConcurrent = true
	} else {
		exists, checkErr := m.podman.ContainerExists(ctx, name)
		if checkErr != nil {
			return errors.Join(createErr, fmt.Errorf("checking %s after create failure: %w", name, checkErr))
		}
		isConcurrent = exists
	}

	if isConcurrent {
		logrus.Infof("%s was created concurrently", name)
		var err error
		for attempts := 0; attempts < 3; attempts++ {
			err = ensure(ctx)
			if err == nil {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return err
	}
	return createErr
}

func isContainerAlreadyExists(err error) bool {
	if errors.Is(err, define.ErrCtrExists) {
		return true
	}
	var podmanErr *errorhandling.ErrorModel
	if errors.As(err, &podmanErr) && podmanErr.ResponseCode == http.StatusConflict {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "already in use") || strings.Contains(msg, define.ErrCtrExists.Error())
}

// ValidateAuthCredentials checks that credentials can be represented safely in an htpasswd file.
func ValidateAuthCredentials(username, password string) error {
	if username == "" {
		return fmt.Errorf("registry username must not be empty")
	}
	if strings.ContainsAny(username, ":\r\n") {
		return fmt.Errorf("registry username must not contain ':', carriage returns, or newlines")
	}
	if password == "" {
		return fmt.Errorf("registry password must not be empty")
	}
	return nil
}

// AuthRegistryRequested reports whether credentials request an authenticated registry.
// Supplying only one credential is rejected rather than silently disabling authentication.
func AuthRegistryRequested(username, password string) (bool, error) {
	if username == "" && password == "" {
		return false, nil
	}
	if err := ValidateAuthCredentials(username, password); err != nil {
		return false, err
	}
	return true, nil
}

func generateHtpasswd(username, password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hashing password: %w", err)
	}
	return fmt.Sprintf("%s:%s", username, string(hash)), nil
}

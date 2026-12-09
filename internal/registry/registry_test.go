// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bootc-dev/bink/internal/config"
	"github.com/bootc-dev/bink/internal/podman/podmantest"
	. "github.com/onsi/gomega"
	"go.podman.io/podman/v6/libpod/define"
	"go.podman.io/podman/v6/pkg/errorhandling"
	"golang.org/x/crypto/bcrypt"
)

func TestIsContainerAlreadyExists(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "container already exists",
			err:  define.ErrCtrExists,
			want: true,
		},
		{
			name: "wrapped container already exists",
			err:  fmt.Errorf("creating registry container: %w", define.ErrCtrExists),
			want: true,
		},
		{
			name: "name already in use",
			err:  errors.New(`the container name "bink-registry" is already in use by abc123`),
			want: true,
		},
		{
			name: "wrapped name already in use",
			err:  fmt.Errorf("creating container: %w", errors.New(`the container name "bink-registry" is already in use`)),
			want: true,
		},
		{
			name: "conflict",
			err: &errorhandling.ErrorModel{
				ResponseCode: http.StatusConflict,
			},
			want: true,
		},
		{
			name: "not found",
			err: &errorhandling.ErrorModel{
				ResponseCode: http.StatusNotFound,
			},
		},
		{
			name: "unrelated error",
			err:  errors.New("network unreachable"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(isContainerAlreadyExists(tt.err)).To(Equal(tt.want))
		})
	}
}

func TestIsPodmanNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "not found",
			err: &errorhandling.ErrorModel{
				ResponseCode: http.StatusNotFound,
			},
			want: true,
		},
		{
			name: "wrapped not found",
			err: errors.Join(errors.New("removing container"), &errorhandling.ErrorModel{
				ResponseCode: http.StatusNotFound,
			}),
			want: true,
		},
		{
			name: "conflict",
			err: &errorhandling.ErrorModel{
				ResponseCode: http.StatusConflict,
			},
		},
		{
			name: "unstructured error",
			err:  errors.New("container not found"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(isPodmanNotFound(tt.err)).To(Equal(tt.want))
		})
	}
}

func TestValidateAuthCredentials(t *testing.T) {
	tests := []struct {
		name     string
		username string
		password string
		wantErr  string
	}{
		{name: "valid", username: "test-user", password: "test-password"},
		{name: "empty username", password: "test-password", wantErr: "registry username must not be empty"},
		{name: "empty password", username: "test-user", wantErr: "registry password must not be empty"},
		{name: "colon in username", username: "test:user", password: "test-password", wantErr: "registry username must not contain ':', carriage returns, or newlines"},
		{name: "newline in username", username: "test\nuser", password: "test-password", wantErr: "registry username must not contain ':', carriage returns, or newlines"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			err := ValidateAuthCredentials(tt.username, tt.password)
			if tt.wantErr == "" {
				g.Expect(err).ToNot(HaveOccurred())
			} else {
				g.Expect(err).To(MatchError(tt.wantErr))
			}
		})
	}
}

func TestAuthRegistryRequested(t *testing.T) {
	tests := []struct {
		name     string
		username string
		password string
		want     bool
		wantErr  string
	}{
		{name: "no credentials"},
		{name: "both credentials", username: "test-user", password: "test-password", want: true},
		{name: "username only", username: "test-user", wantErr: "registry password must not be empty"},
		{name: "password only", password: "test-password", wantErr: "registry username must not be empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			got, err := AuthRegistryRequested(tt.username, tt.password)
			if tt.wantErr == "" {
				g.Expect(err).ToNot(HaveOccurred())
			} else {
				g.Expect(err).To(MatchError(tt.wantErr))
			}
			g.Expect(got).To(Equal(tt.want))
		})
	}
}

func TestGenerateHtpasswd(t *testing.T) {
	g := NewWithT(t)
	entry, err := generateHtpasswd("test-user", "test-password")
	g.Expect(err).ToNot(HaveOccurred())

	username, passwordHash, found := strings.Cut(entry, ":")
	g.Expect(found).To(BeTrue())
	g.Expect(username).To(Equal("test-user"))
	g.Expect(bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte("test-password"))).To(Succeed())
}

func TestPreferredRegistryIP(t *testing.T) {
	tests := []struct {
		name   string
		subnet string
		index  int
		want   string
	}{
		{name: "first slot /24", subnet: "10.89.7.0/24", index: 0, want: "10.89.7.254"},
		{name: "second slot /24", subnet: "10.89.7.0/24", index: 1, want: "10.89.7.253"},
		{name: "first slot /16", subnet: "10.88.0.0/16", index: 0, want: "10.88.255.254"},
		{name: "unaligned subnet", subnet: "10.89.7.17/24", index: 0, want: "10.89.7.254"},
		{name: "small subnet /28", subnet: "192.168.1.16/28", index: 1, want: "192.168.1.29"},
		{name: "too small", subnet: "192.168.1.0/30"},
		{name: "index out of upper half", subnet: "192.168.1.16/28", index: 7},
		{name: "negative index", subnet: "10.89.7.0/24", index: -1},
		{name: "ipv6", subnet: "fd00::/64"},
		{name: "empty", subnet: ""},
		{name: "invalid", subnet: "not-a-subnet"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			got := preferredRegistryIP(tt.subnet, tt.index)
			if tt.want == "" {
				g.Expect(got).To(BeNil())
				return
			}
			g.Expect(got.String()).To(Equal(tt.want))
		})
	}
}

func TestDisconnectFromNetwork(t *testing.T) {
	const clusterNetwork = "test-cluster"

	// networks maps a registry container to the networks it is attached to.
	// A stopped container stays attached but reports an empty address.
	tests := []struct {
		name         string
		networks     map[string][]string
		wantDetached []string
	}{
		{
			name: "stopped registry without an address is detached",
			networks: map[string][]string{
				config.RegistryContainerName: {clusterNetwork},
			},
			wantDetached: []string{config.RegistryContainerName},
		},
		{
			name: "registries on other networks are left alone",
			networks: map[string][]string{
				config.RegistryContainerName:     {config.DefaultNetworkName},
				config.AuthRegistryContainerName: {config.DefaultNetworkName, clusterNetwork},
			},
			wantDetached: []string{config.AuthRegistryContainerName},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)

			var detached []string
			srv := podmantest.New(t)
			srv.Handle("", "networks", "disconnect", func(w http.ResponseWriter, r *http.Request, network string) {
				var req struct{ Container string }
				_ = json.NewDecoder(r.Body).Decode(&req)
				if network == clusterNetwork {
					detached = append(detached, req.Container)
				}
			})
			srv.Handle("", "containers", "exists", func(w http.ResponseWriter, r *http.Request, name string) {
				if _, ok := tt.networks[name]; !ok {
					podmantest.NotFound(w)
					return
				}
				podmantest.NoContent(w)
			})
			srv.Handle("", "containers", "json", func(w http.ResponseWriter, r *http.Request, name string) {
				nets, ok := tt.networks[name]
				if !ok {
					podmantest.NotFound(w)
					return
				}
				attached := map[string]string{}
				for _, n := range nets {
					attached[n] = ""
				}
				podmantest.JSON(w, podmantest.Inspect("exited", attached))
			})

			mgr, err := NewManager()
			g.Expect(err).ToNot(HaveOccurred())

			g.Expect(mgr.DisconnectFromNetwork(context.Background(), clusterNetwork)).To(Succeed())
			g.Expect(detached).To(ConsistOf(tt.wantDetached))
		})
	}
}

// An exited auth registry stays attached to its cluster network without an
// address. Rotating credentials must still reattach the replacement to it and
// report the network, since its address is new.
func TestUpdateAuthRegistryCredentialsKeepsExitedMembership(t *testing.T) {
	networks, connected := updateAuthCredentialsOnClusterNetwork(t, "")
	g := NewWithT(t)
	g.Expect(networks).To(Equal([]string{clusterNetwork}))
	g.Expect(connected).To(HaveKey(clusterNetwork))
	g.Expect(connected[clusterNetwork]).To(Equal([]string{"10.89.0.253"}))
}

// When the previous address is preserved the cluster DNS records are still
// valid, so the network must not be reported for a refresh.
func TestUpdateAuthRegistryCredentialsSkipsUnchangedAddress(t *testing.T) {
	networks, connected := updateAuthCredentialsOnClusterNetwork(t, "10.89.0.7")
	g := NewWithT(t)
	g.Expect(networks).To(BeEmpty())
	g.Expect(connected[clusterNetwork]).To(Equal([]string{"10.89.0.7"}))
}

const clusterNetwork = "test-cluster"

// updateAuthCredentialsOnClusterNetwork rotates the auth registry credentials
// while the old container has oldIP on clusterNetwork. It returns the networks
// reported by the update and the static IPs requested per network connect.
func updateAuthCredentialsOnClusterNetwork(t *testing.T, oldIP string) ([]string, map[string][]string) {
	t.Helper()
	g := NewWithT(t)

	recreated, removed := false, false
	connected := map[string][]string{}

	srv := podmantest.New(t)
	srv.Handle("", "images", "exists", func(w http.ResponseWriter, r *http.Request, name string) {
		podmantest.NoContent(w)
	})
	srv.Handle("", "volumes", "create", func(w http.ResponseWriter, r *http.Request, name string) {
		podmantest.JSON(w, map[string]any{"Name": config.RegistryVolume})
	})
	srv.Handle("", "containers", "create", func(w http.ResponseWriter, r *http.Request, name string) {
		recreated = true
		w.WriteHeader(http.StatusCreated)
		podmantest.JSON(w, map[string]any{"Id": "new"})
	})
	srv.Handle("", "containers", "start", func(w http.ResponseWriter, r *http.Request, name string) {
		podmantest.NoContent(w)
	})
	srv.Handle("", "containers", "stop", func(w http.ResponseWriter, r *http.Request, name string) {
		podmantest.NoContent(w)
	})
	srv.Handle(http.MethodDelete, "containers", "", func(w http.ResponseWriter, r *http.Request, name string) {
		removed = true
		podmantest.JSON(w, []any{})
	})
	srv.Handle("", "containers", "exists", func(w http.ResponseWriter, r *http.Request, name string) {
		if removed && !recreated {
			podmantest.NotFound(w)
			return
		}
		podmantest.NoContent(w)
	})
	srv.Handle("", "containers", "json", func(w http.ResponseWriter, r *http.Request, name string) {
		if !recreated {
			podmantest.JSON(w, podmantest.Inspect("exited", map[string]string{
				config.DefaultNetworkName: "",
				clusterNetwork:            oldIP,
			}))
			return
		}
		networks := map[string]string{config.DefaultNetworkName: config.AuthRegistryStaticIP}
		if ips := connected[clusterNetwork]; len(ips) > 0 {
			networks[clusterNetwork] = ips[0]
		}
		podmantest.JSON(w, podmantest.Inspect("running", networks))
	})
	srv.Handle("", "networks", "json", func(w http.ResponseWriter, r *http.Request, name string) {
		podmantest.JSON(w, map[string]any{
			"name": clusterNetwork,
			"subnets": []map[string]any{
				{"subnet": "10.89.0.0/24", "gateway": "10.89.0.1"},
			},
		})
	})
	srv.Handle("", "networks", "connect", func(w http.ResponseWriter, r *http.Request, network string) {
		var req struct {
			StaticIPs []string `json:"static_ips"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		connected[network] = req.StaticIPs
	})

	mgr, err := NewManager()
	g.Expect(err).ToNot(HaveOccurred())

	networks, err := mgr.UpdateAuthRegistryCredentials(context.Background(), "user", "password")
	g.Expect(err).ToNot(HaveOccurred())
	return networks, connected
}

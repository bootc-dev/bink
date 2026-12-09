// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"

	"github.com/bootc-dev/bink/internal/config"
	"github.com/bootc-dev/bink/internal/podman/podmantest"
	. "github.com/onsi/gomega"
)

// A second stop finds no cluster nodes but must still detach registries left
// attached by a previous stop whose detach failed.
func TestStopDetachesRegistriesWhenNoNodesRemain(t *testing.T) {
	const clusterName = "test-cluster"
	g := NewWithT(t)

	var detached []string
	srv := podmantest.New(t)
	srv.Handle("", "containers", "json", func(w http.ResponseWriter, r *http.Request, name string) {
		if name == "" {
			podmantest.JSON(w, []any{})
			return
		}
		if name != config.RegistryContainerName {
			podmantest.NotFound(w)
			return
		}
		podmantest.JSON(w, podmantest.Inspect("exited", map[string]string{clusterName: ""}))
	})
	srv.Handle("", "containers", "exists", func(w http.ResponseWriter, r *http.Request, name string) {
		if name != config.RegistryContainerName {
			podmantest.NotFound(w)
			return
		}
		podmantest.NoContent(w)
	})
	srv.Handle("", "networks", "disconnect", func(w http.ResponseWriter, r *http.Request, network string) {
		var req struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if network == clusterName {
			detached = append(detached, req.Container)
		}
	})

	viper.Set("cluster.name", clusterName)
	t.Cleanup(func() { viper.Set("cluster.name", "") })

	logger := logrus.New()
	logger.SetOutput(&strings.Builder{})
	g.Expect(runStop(context.Background(), logger, false, false)).To(Succeed())
	g.Expect(detached).To(ConsistOf(config.RegistryContainerName))
}

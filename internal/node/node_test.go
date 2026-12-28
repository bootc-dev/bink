// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"testing"

	"github.com/bootc-dev/bink/internal/config"
)

func TestWithBootcBackend(t *testing.T) {
	tests := []struct {
		name         string
		backend      string
		controlPlane bool
		opts         []NodeOption
		wantMemory   int
		wantFirmware string
	}{
		{
			name:         "composefs control plane",
			backend:      config.BackendComposefs,
			controlPlane: true,
			wantMemory:   config.ComposefsControlPlaneMemory,
			wantFirmware: "uefi",
		},
		{
			name:         "composefs worker keeps memory default",
			backend:      config.BackendComposefs,
			wantMemory:   config.DefaultWorkerMemory,
			wantFirmware: "uefi",
		},
		{
			name:         "ostree sets no defaults",
			backend:      "ostree",
			controlPlane: true,
			wantMemory:   config.DefaultControlPlaneMemory,
		},
		{
			name:         "missing label sets no defaults",
			controlPlane: true,
			wantMemory:   config.DefaultControlPlaneMemory,
		},
		{
			name:         "flags override composefs defaults",
			backend:      config.BackendComposefs,
			controlPlane: true,
			opts:         []NodeOption{WithMemory(4096), WithBootFirmware("bios")},
			wantMemory:   4096,
			wantFirmware: "bios",
		},
		{
			name:         "unset flags keep composefs defaults",
			backend:      config.BackendComposefs,
			controlPlane: true,
			opts:         []NodeOption{WithMemory(0), WithBootFirmware("")},
			wantMemory:   config.ComposefsControlPlaneMemory,
			wantFirmware: "uefi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := &Node{IsControlPlane: tt.controlPlane, Memory: config.DefaultWorkerMemory}
			if tt.controlPlane {
				n.Memory = config.DefaultControlPlaneMemory
			}
			for _, opt := range append([]NodeOption{WithBootcBackend(tt.backend)}, tt.opts...) {
				if err := opt(n); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}
			if n.Memory != tt.wantMemory {
				t.Errorf("memory = %d, want %d", n.Memory, tt.wantMemory)
			}
			if n.BootFirmware != tt.wantFirmware {
				t.Errorf("firmware = %q, want %q", n.BootFirmware, tt.wantFirmware)
			}
		})
	}
}

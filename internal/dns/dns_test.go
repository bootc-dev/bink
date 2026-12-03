// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

package dns

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestHostsEntryUpToDate(t *testing.T) {
	const line = "10.89.7.254 registry registry.cluster.local"
	tests := []struct {
		name  string
		hosts string
		want  bool
	}{
		{
			name:  "matching entry",
			hosts: "10.0.0.10 node1 node1.cluster.local\n" + line + "\n",
			want:  true,
		},
		{
			name:  "stale address",
			hosts: "10.88.0.2 registry registry.cluster.local\n",
		},
		{
			name:  "duplicate entries",
			hosts: line + "\n" + line + "\n",
		},
		{
			name:  "missing entry",
			hosts: "10.88.0.3 auth-registry auth-registry.cluster.local\n",
		},
		{
			name: "empty file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(hostsEntryUpToDate(tt.hosts, "registry", line)).To(Equal(tt.want))
		})
	}
}

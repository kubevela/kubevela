/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package appliesto

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestMatches(t *testing.T) {
	cases := []struct {
		name     string
		rules    []string
		workload string
		want     bool
	}{
		{"empty rules allow anything", nil, "deployments.apps", true},
		{"wildcard", []string{"*"}, "deployments.apps", true},
		{"exact workload", []string{"deployments.apps"}, "deployments.apps", true},
		{"rule with version suffix", []string{"deployments.apps/v1"}, "deployments.apps", true},
		{"workload with version suffix", []string{"deployments.apps"}, "deployments.apps/v1", true},
		{"group wildcard with versioned workload", []string{"*.apps"}, "deployments.apps/v1", true},
		{"group wildcard match", []string{"*.apps"}, "deployments.apps", true},
		{"group wildcard miss", []string{"*.batch"}, "deployments.apps", false},
		{"nested group mismatch", []string{"*.k8s.io"}, "ingresses.networking.k8s.io", false},
		{"nested group exact", []string{"*.networking.k8s.io"}, "ingresses.networking.k8s.io", true},
		{"empty group wildcard rejected", []string{"*."}, "pods", false},
		{"mismatch", []string{"statefulsets.apps"}, "deployments.apps", false},
		{"empty workload allows all", []string{"statefulsets.apps"}, "", true},
		{"autodetect workload allows all", []string{"statefulsets.apps"}, types.AutoDetectWorkloadDefinition, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Matches(tc.rules, tc.workload))
		})
	}
}

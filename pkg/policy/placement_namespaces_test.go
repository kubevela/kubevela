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

package policy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
)

func TestPlacementNamespacesGroupsByCluster(t *testing.T) {
	got := PlacementNamespaces([]v1alpha1.PlacementDecision{
		{Cluster: "spoke-1", Namespace: "service-x"},
		{Cluster: "spoke-1", Namespace: "service-y"},
		{Cluster: "spoke-1", Namespace: "service-x"},
		{Cluster: "spoke-2"},
		{Cluster: "local", Namespace: "prod"},
	}, "team-a")
	require.Equal(t, map[string][]string{
		"spoke-1": {"service-x", "service-y"},
		"spoke-2": {"team-a"},
		"local":   {"prod"},
	}, got, "no namespace keeps the Application's; duplicates collapse")
}

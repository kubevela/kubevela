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

package resourcehealth

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/utils/types"
)

func object(apiVersion, kind string, generation int64, status map[string]interface{}) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]interface{}{"name": "x", "namespace": "default", "generation": generation},
	}}
	if status != nil {
		obj.Object["status"] = status
	}
	return obj
}

func TestKStatus(t *testing.T) {
	tests := []struct {
		name   string
		obj    *unstructured.Unstructured
		code   types.HealthStatusCode
		reason string
	}{{
		name:   "a kind with no status is current, so healthy",
		obj:    object("v1", "ConfigMap", 1, nil),
		code:   types.HealthStatusHealthy,
		reason: "Current",
	}, {
		name: "a Deployment rolling out is progressing",
		obj: object("apps/v1", "Deployment", 2, map[string]interface{}{
			"observedGeneration": int64(1),
		}),
		code:   types.HealthStatusProgressing,
		reason: "InProgress",
	}, {
		name: "a Deployment with every replica available is healthy",
		obj: func() *unstructured.Unstructured {
			o := object("apps/v1", "Deployment", 1, map[string]interface{}{
				"observedGeneration": int64(1),
				"replicas":           int64(1),
				"updatedReplicas":    int64(1),
				"readyReplicas":      int64(1),
				"availableReplicas":  int64(1),
				"conditions": []interface{}{map[string]interface{}{
					"type": "Available", "status": "True",
				}},
			})
			o.Object["spec"] = map[string]interface{}{"replicas": int64(1)}
			return o
		}(),
		code:   types.HealthStatusHealthy,
		reason: "Current",
	}, {
		name: "a custom kind that reports Stalled is unhealthy",
		obj: object("example.com/v1", "Widget", 1, map[string]interface{}{
			"observedGeneration": int64(1),
			"conditions": []interface{}{map[string]interface{}{
				"type": "Stalled", "status": "True", "message": "bad spec",
			}},
		}),
		code:   types.HealthStatusUnHealthy,
		reason: "Failed",
	}, {
		name: "a custom kind whose Established is False is progressing, as a component reads it",
		obj: object("apiextensions.crossplane.io/v1", "CompositeResourceDefinition", 1, map[string]interface{}{
			"observedGeneration": int64(1),
			"conditions": []interface{}{map[string]interface{}{
				"type": "Established", "status": "False", "message": "names not accepted",
			}},
		}),
		code:   types.HealthStatusProgressing,
		reason: "InProgress",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := KStatus(tc.obj)
			require.Equal(t, tc.code, got.Status)
			require.Equal(t, tc.reason, got.Reason)
			require.Equal(t, SourceKStatus, got.Source)
		})
	}
}

// An object kstatus cannot read has kstatus's Unknown as its reason, as every other reading has kstatus's status.
func TestKStatusOfAnUnreadableObject(t *testing.T) {
	obj := object("example.io/v1", "Widget", 1, map[string]interface{}{"observedGeneration": "one"})
	got := KStatus(obj)
	require.Equal(t, types.HealthStatusUnKnown, got.Status)
	require.Equal(t, "Unknown", got.Reason)
	require.NotEmpty(t, got.Message)
}

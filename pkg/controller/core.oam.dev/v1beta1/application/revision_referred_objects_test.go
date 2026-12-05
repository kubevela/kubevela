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

package application

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

func revisionWithReferredSecret(t *testing.T, labels map[string]string) (*v1beta1.ApplicationRevision, string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte("s3cr3t-db-password"))
	secret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name": "db-config", "namespace": "vela-system",
			"annotations": map[string]interface{}{"kubectl.kubernetes.io/last-applied-configuration": encoded},
		},
		"data":       map[string]interface{}{"password": encoded},
		"stringData": map[string]interface{}{"username": "app"},
	}}
	cm := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]interface{}{"name": "settings", "namespace": "vela-system"},
		"data":       map[string]interface{}{"mode": "fast"},
	}}
	h := &AppHandler{app: &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "distribute-db-config", Namespace: "vela-system", Labels: labels},
	}}
	rev, _, err := h.gatherRevisionSpec(&appfile.Appfile{ReferredObjects: []*unstructured.Unstructured{cm, secret}})
	require.NoError(t, err)
	return rev, encoded
}

// A config distribution's revision records its referred Secret by name only.
func TestDistributionRevisionHoldsNoSecretData(t *testing.T) {
	rev, encoded := revisionWithReferredSecret(t, map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution})
	raw, err := json.Marshal(rev.Spec.ReferredObjects)
	require.NoError(t, err)
	require.NotContains(t, string(raw), encoded)
	require.NotContains(t, string(raw), `"username"`)
	require.Contains(t, string(raw), `"name":"db-config"`)
	require.Contains(t, string(raw), `"mode":"fast"`, "objects other than Secrets are recorded as they are")
}

// Any other Application's revision records referred objects in full, which is what a
// rollback replays.
func TestOrdinaryRevisionRecordsReferredObjectsInFull(t *testing.T) {
	rev, encoded := revisionWithReferredSecret(t, nil)
	raw, err := json.Marshal(rev.Spec.ReferredObjects)
	require.NoError(t, err)
	require.Contains(t, string(raw), encoded)
}

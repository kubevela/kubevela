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

package app

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

const validatingWebhookTemplate = "vela-core/templates/admission-webhooks/validatingWebhookConfiguration.yaml"

func revisionWebhook(t *testing.T, kubeVersion string) admissionregistrationv1.ValidatingWebhook {
	t.Helper()
	out, err := renderAdmissionWebhooksOn(t, kubeVersion, nil)
	require.NoError(t, err)
	for _, doc := range strings.Split(out[validatingWebhookTemplate], "\n---") {
		if !strings.Contains(doc, "kind: ValidatingWebhookConfiguration") {
			continue
		}
		cfg := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), cfg))
		for _, w := range cfg.Webhooks {
			if w.Name == "validating.core.oam.dev.v1beta1.applicationrevisions" {
				return w
			}
		}
	}
	t.Fatal("no ApplicationRevision webhook rendered")
	return admissionregistrationv1.ValidatingWebhook{}
}

// The ApplicationRevision webhook skips vela-core's own writes with matchConditions where the
// API server has them (1.27 on), and is rendered without the field on older clusters.
func TestRevisionWebhookMatchConditionsFollowTheClusterVersion(t *testing.T) {
	w := revisionWebhook(t, "v1.30.0")
	require.Len(t, w.MatchConditions, 1)
	require.Contains(t, w.MatchConditions[0].Expression, "system:serviceaccount:vela-system:")
	require.Len(t, revisionWebhook(t, "v1.27.0").MatchConditions, 1)
	require.Empty(t, revisionWebhook(t, "v1.26.3").MatchConditions)
	require.Empty(t, revisionWebhook(t, "v1.21.0").MatchConditions)
}

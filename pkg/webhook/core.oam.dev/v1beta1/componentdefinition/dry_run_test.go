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

package componentdefinition

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// The webhook is registered with sideEffects: NoneOnDryRun, so the API server calls it for
// dry-run requests too. A dry-run ComponentDefinition is never stored, and must leave
// nothing behind; its response still shows the type a real create would get.
func TestADryRunCreatesNoWorkloadDefinition(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dryRun  *bool
		created bool
	}{
		{name: "dry-run", dryRun: ptr.To(true), created: false},
		{name: "a real create", dryRun: ptr.To(false), created: true},
		{name: "dryRun unset", dryRun: nil, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, cli := spokeOnlyMutatingHandler(t)
			sc := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(sc))
			h.Decoder = admission.NewDecoder(sc)

			raw, err := json.Marshal(inferenceServiceDefinition(""))
			require.NoError(t, err)
			resp := h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				DryRun:    tc.dryRun,
				Object:    runtime.RawExtension{Raw: raw},
			}})
			require.True(t, resp.Allowed, "%v", resp.Result)
			require.NotEmpty(t, resp.Patches, "the type is filled in either way")

			err = cli.Get(context.Background(), client.ObjectKey{Name: "inferenceservices.serving.kserve.io", Namespace: "vela-system"}, &v1beta1.WorkloadDefinition{})
			if tc.created {
				require.NoError(t, err)
			} else {
				require.True(t, apierrors.IsNotFound(err), "a dry-run left a WorkloadDefinition behind: %v", err)
			}
		})
	}
}

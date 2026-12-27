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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// Two ComponentDefinitions for a new workload kind can both find no WorkloadDefinition and
// both create it. The one that loses the race still has the WorkloadDefinition it needs.
func TestAWorkloadDefinitionCreatedByAnotherRequestIsAccepted(t *testing.T) {
	for _, tc := range []struct {
		name string
		// beforeCreate runs between the webhook's read and its create.
		beforeCreate func(context.Context, client.WithWatch, client.Object) error
		allowed      bool
	}{
		{
			name: "another request created it first",
			beforeCreate: func(ctx context.Context, cli client.WithWatch, obj client.Object) error {
				return cli.Create(ctx, obj.DeepCopyObject().(client.Object))
			},
			allowed: true,
		},
		{
			name: "any other create error is still refused",
			beforeCreate: func(context.Context, client.WithWatch, client.Object) error {
				return errors.New("no quota left")
			},
			allowed: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(sc))
			cli := fake.NewClientBuilder().WithScheme(sc).WithRESTMapper(meta.NewDefaultRESTMapper(nil)).
				WithInterceptorFuncs(interceptor.Funcs{
					Create: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if err := tc.beforeCreate(ctx, cli, obj); err != nil {
							return err
						}
						return cli.Create(ctx, obj, opts...)
					},
				}).Build()
			h := &MutatingHandler{Client: cli, Decoder: admission.NewDecoder(sc), AutoGenWorkloadDef: true}

			raw, err := json.Marshal(inferenceServiceDefinition(""))
			require.NoError(t, err)
			resp := h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Object:    runtime.RawExtension{Raw: raw},
			}})
			require.Equal(t, tc.allowed, resp.Allowed, "%v", resp.Result)
			if tc.allowed {
				require.NotEmpty(t, resp.Patches, "the type is still filled in")
			}
		})
	}
}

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
	"context"
	"testing"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

const shippedStep = `{"apiVersion":"core.oam.dev/v1beta1","kind":"WorkflowStepDefinition",` +
	`"metadata":{"name":"wait-ready","namespace":"vela-system"},` +
	`"spec":{"schematic":{"cue":{"template":"parameter: {}\n"}}}}`

func addonApp(name, namespace string, objects string) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	app.Spec.Components = []common.ApplicationComponent{{
		Name: appfile.CarriedDefinitionsComponent, Type: "k8s-objects", Properties: rawJSON(`{"objects":[` + objects + `]}`),
	}}
	app.Spec.Workflow = &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{
		{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "wait", Type: "wait-ready"}},
	}}
	return app
}

// An addon installed by the addon component carries its definitions in its
// own Application, which its workflow applies; that workflow may use a step
// it carries before the step exists.
func TestAnAddonApplicationMayUseAStepItCarries(t *testing.T) {
	k8sObjects := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s-objects", Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: `
output: parameter.objects[0]
parameter: {objects: [...{}]}
`}}},
	}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(k8sObjects).Build()}
	req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{UserInfo: authenticationv1.UserInfo{Username: "admin"}}}

	errs, _ := h.ValidateCreate(context.Background(), addonApp("addon-x", oam.SystemDefinitionNamespace, shippedStep), req)
	require.Empty(t, errs)

	errs, _ = h.ValidateCreate(context.Background(), addonApp("x", oam.SystemDefinitionNamespace, shippedStep), req)
	require.NotEmpty(t, errs, "only an addon's own Application")
	errs, _ = h.ValidateCreate(context.Background(), addonApp("addon-x", "team-a", shippedStep), req)
	require.NotEmpty(t, errs, "only in the system namespace")
}

// What an addon carries never stands in for a definition the cluster has.
func TestACarriedStepNeverShadowsAnInstalledOne(t *testing.T) {
	installed := &v1beta1.WorkflowStepDefinition{ObjectMeta: metav1.ObjectMeta{Name: "wait-ready", Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{"installed": "yes"}}}
	base := fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(installed).Build()
	h := (&ValidatingHandler{Client: base}).withCarriedDefinitions(addonApp("addon-x", oam.SystemDefinitionNamespace, shippedStep))

	got := &v1beta1.WorkflowStepDefinition{}
	require.NoError(t, h.Client.Get(context.Background(), client.ObjectKey{Name: "wait-ready", Namespace: oam.SystemDefinitionNamespace}, got))
	require.Equal(t, "yes", got.Labels["installed"])
}

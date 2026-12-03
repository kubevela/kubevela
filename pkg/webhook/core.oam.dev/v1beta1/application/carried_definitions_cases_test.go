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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

const cdUnnamespacedStep = `{"apiVersion":"core.oam.dev/v1beta1","kind":"WorkflowStepDefinition","metadata":{"name":"apply-crds"},` +
	`"spec":{"schematic":{"cue":{"template":"parameter: {}\n"}}}}`

func cdCarriedHandler(t *testing.T, app *v1beta1.Application, withLive bool) *ValidatingHandler {
	t.Helper()
	base := fake.NewClientBuilder().WithScheme(common2.Scheme).Build()
	h := &ValidatingHandler{Client: base}
	if withLive {
		h.Live = base
	}
	return h.withCarriedDefinitions(app)
}

// Only a k8s-objects component named addon-definitions is read, and only the workflow step definitions in it.
func TestCarriedDefinitionsReadOnlyStepsFromTheDefinitionsComponent(t *testing.T) {
	app := addonApp("addon-x", oam.SystemDefinitionNamespace,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"wait-ready","namespace":"vela-system"}},`+
			`{"apiVersion":"other.io/v1","kind":"WorkflowStepDefinition","metadata":{"name":"foreign","namespace":"vela-system"}},`+
			`{"apiVersion":"core.oam.dev/v1beta1","kind":"WorkflowStepDefinition","metadata":{}}`)
	app.Spec.Components = append(app.Spec.Components,
		common.ApplicationComponent{Name: "web", Type: "webservice", Properties: rawJSON(`{"objects":[` + shippedStep + `]}`)},
		common.ApplicationComponent{Name: appfile.CarriedDefinitionsComponent, Type: "k8s-objects"},
	)
	h := cdCarriedHandler(t, app, false)
	assert.False(t, h.carried, "nothing usable is carried, so the handler is returned as it was")

	malformed := addonApp("addon-x", oam.SystemDefinitionNamespace, "")
	malformed.Spec.Components[0].Properties = rawJSON(`{"objects":"not a list"}`)
	assert.False(t, cdCarriedHandler(t, malformed, false).carried)
}

func TestACarriedStepWithoutANamespaceIsInTheSystemNamespace(t *testing.T) {
	h := cdCarriedHandler(t, addonApp("addon-x", oam.SystemDefinitionNamespace, cdUnnamespacedStep), true)
	require.True(t, h.carried)

	for name, c := range map[string]client.Client{"client": h.Client, "live": h.Live} {
		t.Run(name, func(t *testing.T) {
			got := &v1beta1.WorkflowStepDefinition{}
			require.NoError(t, c.Get(context.Background(), client.ObjectKey{Name: "apply-crds", Namespace: oam.SystemDefinitionNamespace}, got))
			assert.Equal(t, "apply-crds", got.Name)
			assert.Equal(t, oam.SystemDefinitionNamespace, got.Namespace)
		})
	}
}

func TestCarriedReaderAnswersOnlyForACarriedStep(t *testing.T) {
	h := cdCarriedHandler(t, addonApp("addon-x", oam.SystemDefinitionNamespace, shippedStep), false)
	ctx := context.Background()
	key := client.ObjectKey{Name: "wait-ready", Namespace: oam.SystemDefinitionNamespace}

	u := &unstructured.Unstructured{}
	u.SetAPIVersion("core.oam.dev/v1beta1")
	u.SetKind("WorkflowStepDefinition")
	require.NoError(t, h.Client.Get(ctx, key, u))
	assert.Equal(t, "wait-ready", u.GetName())

	err := h.Client.Get(ctx, client.ObjectKey{Name: "missing", Namespace: oam.SystemDefinitionNamespace}, &v1beta1.WorkflowStepDefinition{})
	assert.True(t, apierrors.IsNotFound(err), "a step the addon does not carry is still not found")

	cm := &unstructured.Unstructured{}
	cm.SetAPIVersion("v1")
	cm.SetKind("ConfigMap")
	assert.True(t, apierrors.IsNotFound(h.Client.Get(ctx, key, cm)), "an unstructured object of another kind is not answered")

	assert.True(t, apierrors.IsNotFound(h.Client.Get(ctx, key, &corev1.ConfigMap{})), "a typed object of another kind is not answered")
}

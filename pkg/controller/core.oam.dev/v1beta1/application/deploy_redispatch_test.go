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
	"encoding/json"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/multicluster"
)

const deployTestCMComponentTemplate = `
output: {
	apiVersion: "v1"
	kind: "ConfigMap"
	metadata: {
		name: parameter.name
	}
	data: parameter.data
}
parameter: {
	name: string
	data: [string]: string
}
`

func newDeployTestComponentDef(name, tmpl string, annotations map[string]string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   "vela-system",
			Annotations: annotations,
		},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload: common.WorkloadTypeDescriptor{
				Definition: common.WorkloadGVK{APIVersion: "v1", Kind: "ConfigMap"},
			},
			Status: &common.Status{
				HealthPolicy: `isHealth: true`,
			},
			Schematic: &common.Schematic{
				CUE: &common.CUE{Template: tmpl},
			},
		},
	}
}

func deployTestComp(name, defType string, props map[string]interface{}, dependsOn ...string) common.ApplicationComponent {
	raw, err := json.Marshal(props)
	if err != nil {
		panic(err)
	}
	return common.ApplicationComponent{
		Name:       name,
		Type:       defType,
		Properties: &runtime.RawExtension{Raw: raw},
		DependsOn:  dependsOn,
	}
}

func setupDeployHandler(t *testing.T, cli client.Client, app *v1beta1.Application, defs ...*v1beta1.ComponentDefinition) (*AppHandler, *appfile.Parser, *appfile.Appfile) {
	t.Helper()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Set(nil) })
	ctx := context.Background()
	parser := appfile.NewApplicationParser(cli)
	af, err := parser.GenerateAppFile(ctx, app)
	require.NoError(t, err)

	compDefs := make(map[string]*v1beta1.ComponentDefinition, len(defs))
	for _, d := range defs {
		compDefs[d.Name] = d.DeepCopy()
	}
	appRev := &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Name: app.Name + "-v1", Namespace: app.Namespace},
		Spec: v1beta1.ApplicationRevisionSpec{
			Application:          *app.DeepCopy(),
			ComponentDefinitions: compDefs,
		},
	}
	rk, err := appkeeper.New(ctx, cli, app)
	require.NoError(t, err)
	h := &AppHandler{
		Client:         cli,
		app:            app,
		currentAppRev:  appRev,
		resourceKeeper: rk,
		services:       append([]common.ApplicationComponentStatus(nil), app.Status.Services...),
	}
	return h, parser, af
}

func runDeployToCompletion(t *testing.T, cli client.Client, app *v1beta1.Application, defs []*v1beta1.ComponentDefinition, maxTicks int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < maxTicks; i++ {
		h, parser, af := setupDeployHandler(t, cli, app, defs...)
		exec := multicluster.NewDeployWorkflowStepExecutor(
			cli,
			af,
			h.applyComponentFunc(parser, af),
			h.checkComponentHealthForDeploy(parser, af),
			func(ctx context.Context, comp common.ApplicationComponent) (*appfile.Component, error) {
				return parser.ParseComponentFromRevisionAndClient(ctx, comp, h.currentAppRev)
			},
			multicluster.DeployParameter{Parallelism: 1},
		)
		healthy, reason, err := exec.Deploy(ctx)
		require.NoError(t, err, "tick %d failed", i)
		app.Status.Services = h.services
		if healthy {
			return
		}
		t.Logf("tick %d waiting: %s", i, reason)
	}
	t.Fatalf("deploy step did not complete within %d ticks", maxTicks)
}

// Regression test for #8066: an explicit deploy step must re-apply a healthy
// component that reads another component via $(component.<name>...) when the
// producer's live object changes, while leaving the status health check intact.
func TestDeployStepReappliesComponentReadOnProducerChange(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCelExpressions, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.RequireCelExpressionOptIn, true)

	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dsr"}}
	cmDef := newDeployTestComponentDef("test-cm", deployTestCMComponentTemplate, nil)
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "explicit",
			Namespace:   "dsr",
			Generation:  1,
			Annotations: map[string]string{oam.AnnotationCelExpressions: "true"},
		},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{
				deployTestComp("db", "test-cm", map[string]interface{}{
					"name": "explicit-db",
					"data": map[string]interface{}{"k": "v"},
				}),
				deployTestComp("reader", "test-cm", map[string]interface{}{
					"name": "explicit-reader",
					"data": map[string]interface{}{
						"host": `$(component.db.output.metadata.annotations["example.com/host"])`,
					},
				}),
			},
		},
	}

	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(ns, cmDef, app).Build()

	// Seed the producer ConfigMap first by running one deploy tick (db is created,
	// reader waits for db to be ready with the annotation).
	h, parser, af := setupDeployHandler(t, cli, app, cmDef)
	exec := multicluster.NewDeployWorkflowStepExecutor(
		cli, af, h.applyComponentFunc(parser, af), h.checkComponentHealthForDeploy(parser, af),
		func(ctx context.Context, comp common.ApplicationComponent) (*appfile.Component, error) {
			return parser.ParseComponentFromRevisionAndClient(ctx, comp, h.currentAppRev)
		},
		multicluster.DeployParameter{Parallelism: 1},
	)
	healthy, _, err := exec.Deploy(ctx)
	require.NoError(t, err)
	require.False(t, healthy)
	app.Status.Services = h.services

	// Annotate the live producer with db-1 and finish the initial deploy.
	var dbCM corev1.ConfigMap
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "explicit-db"}, &dbCM))
	if dbCM.Annotations == nil {
		dbCM.Annotations = map[string]string{}
	}
	dbCM.Annotations["example.com/host"] = "db-1"
	require.NoError(t, cli.Update(ctx, &dbCM))

	runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{cmDef}, 5)

	var readerCM corev1.ConfigMap
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "explicit-reader"}, &readerCM))
	require.Equal(t, "db-1", readerCM.Data["host"])

	// Update the producer's live annotation to db-2 (simulating a live change
	// before a workflow restart).
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "explicit-db"}, &dbCM))
	dbCM.Annotations["example.com/host"] = "db-2"
	require.NoError(t, cli.Update(ctx, &dbCM))

	// Status health check still reports the live reader healthy; the deploy
	// step's health check detects the changed render hash and asks for apply.
	h, parser, af = setupDeployHandler(t, cli, app, cmDef)
	readerComp := af.Components[1]
	statusHealthy, _, _, _, err := h.checkComponentHealth(parser, af)(ctx, readerComp, nil, "local", "")
	require.NoError(t, err)
	require.True(t, statusHealthy, "status health check must stay healthy")

	deployHealthy, _, _, _, err := h.checkComponentHealthForDeploy(parser, af)(ctx, readerComp, nil, "local", "")
	require.NoError(t, err)
	require.False(t, deployHealthy, "deploy health check must request re-apply when render changed")

	// Running the deploy step again updates explicit-reader to db-2.
	runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{cmDef}, 5)

	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "explicit-reader"}, &readerCM))
	require.Equal(t, "db-2", readerCM.Data["host"])
}

// A chain of component reads (db -> middle -> leaf) inside one explicit deploy
// step must both converge on initial deploy and propagate updates across the
// full chain without hanging on dependents.
func TestDeployStepReappliesChainedComponentReads(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCelExpressions, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.RequireCelExpressionOptIn, true)

	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dsr"}}
	cmDef := newDeployTestComponentDef("test-cm", deployTestCMComponentTemplate, nil)
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "chain",
			Namespace:   "dsr",
			Generation:  1,
			Annotations: map[string]string{oam.AnnotationCelExpressions: "true"},
		},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{
				deployTestComp("db", "test-cm", map[string]interface{}{
					"name": "chain-db",
					"data": map[string]interface{}{"k": "v"},
				}),
				deployTestComp("middle", "test-cm", map[string]interface{}{
					"name": "chain-middle",
					"data": map[string]interface{}{
						"host": `$(component.db.output.metadata.annotations["example.com/host"])`,
					},
				}),
				deployTestComp("leaf", "test-cm", map[string]interface{}{
					"name": "chain-leaf",
					"data": map[string]interface{}{
						"host": `$(component.middle.output.data.host)`,
					},
				}),
			},
		},
	}

	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(ns, cmDef, app).Build()

	// Create db on tick 1.
	h, parser, af := setupDeployHandler(t, cli, app, cmDef)
	exec := multicluster.NewDeployWorkflowStepExecutor(
		cli, af, h.applyComponentFunc(parser, af), h.checkComponentHealthForDeploy(parser, af),
		func(ctx context.Context, comp common.ApplicationComponent) (*appfile.Component, error) {
			return parser.ParseComponentFromRevisionAndClient(ctx, comp, h.currentAppRev)
		},
		multicluster.DeployParameter{Parallelism: 1},
	)
	_, _, err := exec.Deploy(ctx)
	require.NoError(t, err)
	app.Status.Services = h.services

	var dbCM corev1.ConfigMap
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-db"}, &dbCM))
	dbCM.Annotations = map[string]string{"example.com/host": "db-1"}
	require.NoError(t, cli.Update(ctx, &dbCM))

	runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{cmDef}, 6)

	var middleCM, leafCM corev1.ConfigMap
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-middle"}, &middleCM))
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-leaf"}, &leafCM))
	require.Equal(t, "db-1", middleCM.Data["host"])
	require.Equal(t, "db-1", leafCM.Data["host"])

	// Change db annotation and re-run deploy: both middle and leaf must update.
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-db"}, &dbCM))
	dbCM.Annotations["example.com/host"] = "db-2"
	require.NoError(t, cli.Update(ctx, &dbCM))

	runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{cmDef}, 6)

	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-middle"}, &middleCM))
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "chain-leaf"}, &leafCM))
	require.Equal(t, "db-2", middleCM.Data["host"])
	require.Equal(t, "db-2", leafCM.Data["host"])
}

// Explicit deploy step must also honour definition-level redispatch-on-workflow-run
// and Application auto-update, including when components depend on one another.
func TestDeployStepReappliesDefinitionRedispatchAndAutoUpdate(t *testing.T) {
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dsr"}}

	const tmplV1 = `
output: {
	apiVersion: "v1"
	kind: "ConfigMap"
	metadata: { name: parameter.name }
	data: { version: "v1" }
}
parameter: { name: string }
`
	const tmplV2 = `
output: {
	apiVersion: "v1"
	kind: "ConfigMap"
	metadata: { name: parameter.name }
	data: { version: "v2" }
}
parameter: { name: string }
`

	cases := []struct {
		name           string
		defAnnotations map[string]string
		appAnnotations map[string]string
	}{
		{
			name:           "definition redispatch-on-workflow-run",
			defAnnotations: map[string]string{velatypes.AnnoDefinitionRedispatchOnWorkflowRun: "true"},
		},
		{
			name:           "application auto-update",
			appAnnotations: map[string]string{oam.AnnotationAutoUpdate: "true"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := newDeployTestComponentDef("ver-cm", tmplV1, tc.defAnnotations)
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "auto-app",
					Namespace:   "dsr",
					Generation:  1,
					Annotations: tc.appAnnotations,
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						deployTestComp("first", "ver-cm", map[string]interface{}{"name": "first-cm"}),
						deployTestComp("second", "ver-cm", map[string]interface{}{"name": "second-cm"}, "first"),
					},
				},
			}

			cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(ns, def, app).Build()
			runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{def}, 6)

			var firstCM, secondCM corev1.ConfigMap
			require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "first-cm"}, &firstCM))
			require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "second-cm"}, &secondCM))
			require.Equal(t, "v1", firstCM.Data["version"])
			require.Equal(t, "v1", secondCM.Data["version"])

			// Update the definition template to v2 and re-run deploy.
			defV2 := def.DeepCopy()
			defV2.Spec.Schematic.CUE.Template = tmplV2
			require.NoError(t, cli.Update(ctx, defV2))

			runDeployToCompletion(t, cli, app, []*v1beta1.ComponentDefinition{defV2}, 6)

			require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "first-cm"}, &firstCM))
			require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "dsr", Name: "second-cm"}, &secondCM))
			require.Equal(t, "v2", firstCM.Data["version"])
			require.Equal(t, "v2", secondCM.Data["version"])
		})
	}
}

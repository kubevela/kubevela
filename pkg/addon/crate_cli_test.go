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

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// cliInstall runs the CLI install of pkg against a fake hub and returns the
// addon Application it created.
func cliInstall(t *testing.T, pkg *InstallPackage, objs ...client.Object) (*v1beta1.Application, error) {
	t.Helper()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing(
		schema.GroupVersionKind{Group: "x.io", Version: "v1", Kind: "Thing"})).WithObjects(objs...).Build()
	var events []string
	h := NewAddonInstaller(context.Background(), cli, nil, recordingApplicator{&events}, nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = pkg
	if err := h.dispatchAddonResource(context.Background(), pkg); err != nil {
		return nil, err
	}
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Namespace: oam.SystemDefinitionNamespace, Name: "addon-" + pkg.Name}, app))
	return app, nil
}

func cliComponent(t *testing.T, app *v1beta1.Application, name string) cliComp {
	t.Helper()
	for _, c := range app.Spec.Components {
		if c.Name == name {
			props := map[string]interface{}{}
			if c.Properties != nil {
				require.NoError(t, json.Unmarshal(c.Properties.Raw, &props))
			}
			return cliComp{ApplicationComponent: c, props: props}
		}
	}
	t.Fatalf("no component %s in %v", name, componentNamesOf(app))
	return cliComp{}
}

type cliComp struct {
	common2.ApplicationComponent
	props map[string]interface{}
}

func componentNamesOf(app *v1beta1.Application) []string {
	var out []string
	for _, c := range app.Spec.Components {
		out = append(out, c.Name)
	}
	return out
}

func resourcesPackage(name string) *InstallPackage {
	return &InstallPackage{
		Meta:          Meta{Name: name, Version: "1.0.0"},
		AppTemplate:   &v1beta1.Application{},
		YAMLTemplates: []ElementFile{{Name: "crd.yaml", Data: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: crd-stand-in\n"}},
	}
}

func TestCLIInstallsImportedCrates(t *testing.T) {
	pkg := resourcesPackage("storage")
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Version: "1.0.0"}}
	pkg.Plan = &Plan{Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false}}}}

	app, err := cliInstall(t, pkg)
	require.NoError(t, err)
	c := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, "crate", c.Type)
	assert.Equal(t, "1.0.0", c.props["version"])
	assert.Equal(t, map[string]interface{}{"v1": false}, c.props["lines"])
	assert.Equal(t, []string{"storage-resources"}, c.DependsOn)
}

func TestCLIInstallsInlineCrates(t *testing.T) {
	pkg := resourcesPackage("storage")
	files := s3CrateFiles("crates/aws-s3", "aws-s3")
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))

	app, err := cliInstall(t, pkg)
	require.NoError(t, err)
	c := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, "k8s-objects", c.Type)
	assert.Equal(t, []string{"storage-resources"}, c.DependsOn)
	owned := c.props["objects"].([]interface{})[0].(map[string]interface{})
	assert.Equal(t, "crate-aws-s3", owned["metadata"].(map[string]interface{})["name"])
}

func TestCLIInstallKeepsCratesOnTheHub(t *testing.T) {
	pkg := resourcesPackage("storage")
	pkg.AppTemplate.Spec.Policies = []v1beta1.AppPolicy{{Name: "spokes", Type: "topology", Properties: &runtime.RawExtension{Raw: []byte(`{"clusters":["spoke-1"]}`)}}}
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true}}

	app, err := cliInstall(t, pkg)
	require.NoError(t, err)
	var policies []string
	for _, p := range app.Spec.Policies {
		policies = append(policies, p.Name)
	}
	assert.Contains(t, policies, "addon-crates-hub")
	require.NotNil(t, app.Spec.Workflow)
	last := app.Spec.Workflow.Steps[len(app.Spec.Workflow.Steps)-1]
	assert.Equal(t, "deploy-addon-crates", last.Name)
}

func TestCLIInstallAddsCrateStepsToTheAddonsWorkflow(t *testing.T) {
	pkg := resourcesPackage("storage")
	pkg.AppTemplate.Spec.Workflow = &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "own", Type: "suspend"}}}}
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true}}

	app, err := cliInstall(t, pkg)
	require.NoError(t, err)
	var names []string
	for _, s := range app.Spec.Workflow.Steps {
		names = append(names, s.Name)
	}
	assert.Equal(t, "own", names[0])
	assert.Contains(t, names[len(names)-1], "aws-s3")
}

func TestCLIInstallWithoutCratesWritesNoWorkflow(t *testing.T) {
	app, err := cliInstall(t, resourcesPackage("storage"))
	require.NoError(t, err)
	assert.Nil(t, app.Spec.Workflow)
}

func TestCLIInstallChecksInlineCrateRequirements(t *testing.T) {
	pkg := resourcesPackage("storage")
	files := s3CrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/_crate.cue"] += "\nsystem: {featureGates: [\"EnableDefinitionInheritance\"], apis: [{group: \"x.io\", kind: \"Thing\"}, {group: \"y.io\", kind: \"Other\"}]}\n"
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	gates := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace,
			Annotations: map[string]string{features.FeatureGatesVersionAnnotation: "v1.12.0"}},
		Data: map[string]string{"EnableDefinitionInheritance": "false"},
	}

	_, err := cliInstall(t, pkg, gates)
	require.Error(t, err)
	assert.True(t, errors.Is(err, crate.ErrRequirementNotMet))
	assert.Contains(t, err.Error(), "feature gate EnableDefinitionInheritance, which is off")
	assert.Contains(t, err.Error(), "the API Other.y.io")
	assert.NotContains(t, err.Error(), "Thing.x.io")
}

func TestCLIHubFacts(t *testing.T) {
	gates := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace,
			Annotations: map[string]string{features.FeatureGatesVersionAnnotation: "v1.12.1"}},
		Data: map[string]string{"EnableCrateComponent": "true"},
	}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing()).WithObjects(gates).Build()
	h := NewAddonInstaller(context.Background(), cli, nil, nil, nil, &Registry{Name: "r"}, nil, nil, nil)

	cluster, facts, err := h.cliHub(context.Background())()
	require.NoError(t, err)
	assert.Equal(t, "v1.12.1", cluster.VelaVersion, "the version vela-core published with its gates")
	assert.Equal(t, "v1.12.1", facts.VelaVersion)
	on, known := facts.Gate("EnableCrateComponent")
	assert.True(t, on && known)
	_, known = facts.Gate("EnableTimeTravel")
	assert.False(t, known)

	t.Run("without published gates, no gate is known", func(t *testing.T) {
		h := NewAddonInstaller(context.Background(), fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build(), nil, nil, nil, &Registry{Name: "r"}, nil, nil, nil)
		_, facts, err := h.cliHub(context.Background())()
		require.NoError(t, err)
		_, known := facts.Gate("EnableCrateComponent")
		assert.False(t, known)
	})
}

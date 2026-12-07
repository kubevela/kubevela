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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// installerHandler is a handler whose access reviews let only platform-admin create Applications
// in vela-system, serving objects.
func installerHandler(t *testing.T, objects ...client.Object) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	require.NoError(t, authv1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	return &ValidatingHandler{controllerUsername: "system:serviceaccount:vela-system:kubevela",
		Client: &platformAdmins{Client: cli, admins: map[string]bool{"platform-admin": true}}}
}

func installerApp(components ...common.ApplicationComponent) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team-a"},
		Spec:       v1beta1.ApplicationSpec{Components: components},
	}
}

func installerComponent(name, typ, properties string) common.ApplicationComponent {
	c := common.ApplicationComponent{Name: name, Type: typ}
	if properties != "" {
		c.Properties = &runtime.RawExtension{Raw: []byte(properties)}
	}
	return c
}

func typeOverride(typ string) v1beta1.AppPolicy {
	return v1beta1.AppPolicy{Name: "o", Type: "override",
		Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"name":"c","type":"` + typ + `"}]}`)}}
}

// requesterErrs are the errors the checks on who is asking give app.
func requesterErrs(h *ValidatingHandler, app, oldApp *v1beta1.Application, req admission.Request) field.ErrorList {
	errs, _ := h.validateRequester(context.Background(), app, oldApp, req)
	return errs
}

func forbiddenAt(errs field.ErrorList) []string {
	var at []string
	for _, e := range errs {
		if e.Type == field.ErrorTypeForbidden {
			at = append(at, e.Field)
		}
	}
	return at
}

// Every spelling that renders the addon definition makes the controller install an addon, so the
// author needs the installer right whatever the spelling: a pinned revision, a version range, a
// type set by a policy, or a definition built on addon.
func TestEverySpellingOfAddonNeedsTheInstallerRight(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableAddonComponent, true)
	child := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "team-addon", Namespace: "team-a"},
		Spec:       v1beta1.ComponentDefinitionSpec{Extends: "addon"},
	}
	grandchild := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "team-addon-lite", Namespace: "team-a"},
		Spec:       v1beta1.ComponentDefinitionSpec{Extends: "team-addon@v1"},
	}
	revision := func(n int64) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("team-addon-v%d", n), Namespace: "team-a"},
			Spec:       v1beta1.DefinitionRevisionSpec{DefinitionType: common.ComponentType, Revision: n, ComponentDefinition: *child},
		}
	}
	h := installerHandler(t, child, grandchild, revision(1), revision(2))

	for _, typ := range []string{"addon", "addon@v1", "addon@v1.0", "addon@v2.3.4", "team-addon", "team-addon@v2", "team-addon-lite"} {
		t.Run(typ, func(t *testing.T) {
			app := installerApp(installerComponent("c", typ, ""))
			errs := requesterErrs(h, app, nil, requestBy("tenant"))
			require.Equal(t, []string{"spec.components[0].type"}, forbiddenAt(errs), errs.ToAggregate())
			require.Contains(t, errs[0].Detail, `installing an addon needs the right to create Applications in namespace "vela-system"`)
			require.Empty(t, requesterErrs(h, app, nil, requestBy("platform-admin")))
		})
	}

	t.Run("set by an override policy", func(t *testing.T) {
		app := installerApp(installerComponent("c", "webservice", ""))
		app.Spec.Policies = []v1beta1.AppPolicy{typeOverride("addon@v1")}
		errs := requesterErrs(h, app, nil, requestBy("tenant"))
		require.Len(t, forbiddenAt(errs), 1, errs.ToAggregate())
		require.Contains(t, errs[0].Field, "spec.policies[0]")
		require.Empty(t, requesterErrs(h, app, nil, requestBy("platform-admin")))
	})

	t.Run("a pinned revision is judged as that revision", func(t *testing.T) {
		now := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "box", Namespace: oam.SystemDefinitionNamespace}}
		v2 := &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "box-v2", Namespace: oam.SystemDefinitionNamespace},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.ComponentType, Revision: 2,
				ComponentDefinition: v1beta1.ComponentDefinition{
					ObjectMeta: metav1.ObjectMeta{Name: "box", Namespace: oam.SystemDefinitionNamespace},
					Spec:       v1beta1.ComponentDefinitionSpec{Extends: "addon"},
				}},
		}
		h := installerHandler(t, now, v2)
		require.Len(t, forbiddenAt(requesterErrs(h, installerApp(installerComponent("c", "box@v2", "")), nil, requestBy("tenant"))), 1,
			"box extends nothing now, but its revision v2 extended addon")
		require.Empty(t, requesterErrs(h, installerApp(installerComponent("c", "box", "")), nil, requestBy("tenant")))
	})

	t.Run("only a component installs", func(t *testing.T) {
		app := installerApp(installerComponent("c", "webservice", ""))
		app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: "addon"}}
		require.Empty(t, requesterErrs(h, app, nil, requestBy("tenant")), "a trait named addon renders no addon")
	})

	t.Run("an extends chain longer than inheritance allows", func(t *testing.T) {
		var defs []client.Object
		for i := 0; i <= appfile.MaxInheritanceDepth; i++ {
			defs = append(defs, &v1beta1.ComponentDefinition{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("deep-%d", i), Namespace: oam.SystemDefinitionNamespace},
				Spec:       v1beta1.ComponentDefinitionSpec{Extends: fmt.Sprintf("deep-%d", i+1)},
			})
		}
		defs = append(defs, &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("deep-%d", appfile.MaxInheritanceDepth+1), Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.ComponentDefinitionSpec{Extends: "addon"},
		})
		errs := requesterErrs(installerHandler(t, defs...), installerApp(installerComponent("c", "deep-0", "")), nil, requestBy("platform-admin"))
		require.Len(t, errs, 1, "the walk stops and refuses rather than reading every level")
		require.Equal(t, field.ErrorTypeInternal, errs[0].Type)
		require.Contains(t, errs[0].Detail, "extends more than")
	})

	t.Run("an unrelated type is not an addon", func(t *testing.T) {
		for _, typ := range []string{"webservice", "addons", "my-addon", "addon-x@v1"} {
			app := installerApp(installerComponent("c", typ, ""))
			require.Empty(t, requesterErrs(h, app, nil, requestBy("tenant")), typ)
		}
	})
}

// A crate component makes the controller create the crate's Application in vela-system and its
// cluster-scoped objects, as an addon component does, so it needs the same right.
func TestCrateComponentsNeedTheInstallerRight(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableCrateComponent, true)
	h := installerHandler(t)
	controller := h.controllerUsername

	for _, typ := range []string{"crate", "crate@v1", "crate@v1.0.0"} {
		t.Run(typ, func(t *testing.T) {
			app := installerApp(installerComponent("c", typ, `{"crate":"aws-s3","version":"1.0.0"}`))
			errs := requesterErrs(h, app, nil, requestBy("tenant"))
			require.Equal(t, []string{"spec.components[0].type"}, forbiddenAt(errs), errs.ToAggregate())
			require.Contains(t, errs[0].Detail, `installing a crate needs the right to create Applications in namespace "vela-system"`)
			require.Empty(t, requesterErrs(h, app, nil, requestBy("platform-admin")))
		})
	}

	t.Run("set by an override policy", func(t *testing.T) {
		app := installerApp(installerComponent("c", "webservice", ""))
		app.Spec.Policies = []v1beta1.AppPolicy{typeOverride("crate")}
		require.Len(t, forbiddenAt(requesterErrs(h, app, nil, requestBy("tenant"))), 1)
	})

	t.Run("dispatched by the controller", func(t *testing.T) {
		app := installerApp(installerComponent("c", "crate", `{"crate":"aws-s3"}`))
		app.Labels = map[string]string{oam.LabelAppName: "addon-x", oam.LabelAppNamespace: oam.SystemDefinitionNamespace}
		require.Empty(t, requesterErrs(h, app, nil, requestBy(controller)),
			"an addon's own Application, in vela-system, installs the crates the addon holds")
		app.Labels = map[string]string{oam.LabelAppName: "outer", oam.LabelAppNamespace: "team-a"}
		errs := requesterErrs(h, app, nil, requestBy(controller))
		require.Len(t, forbiddenAt(errs), 1, "a tenant's nested Application cannot reach it through the controller")
		require.Contains(t, errs[0].Detail, "a crate component can be dispatched only from an Application in namespace")
	})

	t.Run("an addon's own Application, dispatched for an addon component elsewhere", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableAddonComponent, true)
		withAddon := installerApp(installerComponent("platform", "addon", `{"addon":"widget"}`))
		withAddon.Name = "with-addon"
		withoutAddon := installerApp(installerComponent("web", "webservice", ""))
		withoutAddon.Name = "without-addon"
		admitting := installerHandler(t)
		require.NotEmpty(t, forbiddenAt(requesterErrs(admitting, withAddon, nil, requestBy("tenant"))),
			"only a user with the right gets the dispatching Application admitted")
		require.Empty(t, requesterErrs(admitting, withAddon, nil, requestBy("platform-admin")))
		h := installerHandler(t, withAddon, withoutAddon)
		addonApp := func(namespace, dispatcher string, components ...common.ApplicationComponent) *v1beta1.Application {
			app := installerApp(components...)
			app.Namespace = namespace
			app.Labels = map[string]string{oam.LabelAppName: dispatcher, oam.LabelAppNamespace: "team-a"}
			return app
		}
		crate := installerComponent("aws-s3", "crate", `{"crate":"aws-s3"}`)
		sys := oam.SystemDefinitionNamespace

		require.Empty(t, requesterErrs(h, addonApp(sys, "with-addon", crate), nil, requestBy(controller)),
			"the addon component was checked when its Application was admitted")
		for name, app := range map[string]*v1beta1.Application{
			"dispatched by an Application with no addon": addonApp(sys, "without-addon", crate),
			"dispatched by an Application not there":     addonApp(sys, "gone", crate),
			"outside the system namespace":               addonApp("team-a", "with-addon", crate),
			"carrying an addon too":                      addonApp(sys, "with-addon", crate, installerComponent("other", "addon", `{"addon":"other"}`)),
		} {
			require.NotEmpty(t, forbiddenAt(requesterErrs(h, app, nil, requestBy(controller))), name)
		}
	})

	t.Run("gate off", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableCrateComponent, false)
		app := installerApp(installerComponent("c", "crate", ""))
		require.Empty(t, requesterErrs(h, app, nil, requestBy("tenant")))
	})
}

// An update that leaves the installer components as they were installs nothing new, so an
// Application admitted before the check keeps taking label, annotation and other changes. Any
// change to what is installed is checked.
func TestInstallerUpdatesAreCheckedOnlyWhenTheInstallChanges(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableAddonComponent, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableCrateComponent, true)
	h := installerHandler(t)
	tenant := requestBy("tenant")

	for _, typ := range []string{"crate", "addon", "addon@v1"} {
		t.Run(typ, func(t *testing.T) {
			old := installerApp(installerComponent("c", typ, `{"crate":"aws-s3","addon":"fluxcd","version":"1.0.0"}`),
				installerComponent("web", "webservice", `{"image":"nginx"}`))

			relabelled := old.DeepCopy()
			relabelled.Labels = map[string]string{"team": "a"}
			require.Empty(t, requesterErrs(h, relabelled, old, tenant), "metadata only")

			otherComponent := old.DeepCopy()
			otherComponent.Spec.Components[1].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"nginx:2"}`)}
			require.Empty(t, requesterErrs(h, otherComponent, old, tenant), "another component changed")

			newVersion := old.DeepCopy()
			newVersion.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"crate":"aws-s3","addon":"fluxcd","version":"2.0.0"}`)}
			require.Len(t, forbiddenAt(requesterErrs(h, newVersion, old, tenant)), 1, "a new version installs something new")

			added := old.DeepCopy()
			added.Spec.Components = append(added.Spec.Components, installerComponent("c2", typ, `{"crate":"other","addon":"other"}`))
			require.Len(t, forbiddenAt(requesterErrs(h, added, old, tenant)), 2, "every installer use is checked once one changes")

			moved := old.DeepCopy()
			moved.Spec.Policies = []v1beta1.AppPolicy{typeOverride(typ)}
			require.NotEmpty(t, forbiddenAt(requesterErrs(h, moved, old, tenant)), "a policy that sets the type is a change")
		})
	}

	t.Run("what an unchanged addon component installs can still change around it", func(t *testing.T) {
		old := installerApp(installerComponent("c", "addon", `{"addon":"fluxcd"}`), installerComponent("web", "webservice", ""))
		for name, change := range map[string]func(*v1beta1.Application){
			"an override that patches its properties": func(a *v1beta1.Application) {
				a.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: "override",
					Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"name":"c","properties":{"addon":"other"}}]}`)}}}
			},
			"a topology policy": func(a *v1beta1.Application) {
				a.Spec.Policies = []v1beta1.AppPolicy{{Name: "t", Type: "topology",
					Properties: &runtime.RawExtension{Raw: []byte(`{"clusters":["local"]}`)}}}
			},
			"a workflow": func(a *v1beta1.Application) {
				a.Spec.Workflow = &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "d", Type: "deploy"}}}}
			},
		} {
			app := old.DeepCopy()
			change(app)
			require.Len(t, forbiddenAt(requesterErrs(h, app, old, tenant)), 1, name)
		}

		reads := installerApp(installerComponent("c", "addon", `{"addon":"$(sources.pick.name)"}`), installerComponent("web", "webservice", ""))
		app := reads.DeepCopy()
		app.Spec.Components[1].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"nginx:2"}`)}
		require.Len(t, forbiddenAt(requesterErrs(h, app, reads, tenant)), 1, "an expression can read what the other component changed")

		reads = old.DeepCopy()
		reads.Spec.Components[0].Inputs = workflowv1alpha1.StepInputs{{From: "out", ParameterKey: "addon"}}
		app = reads.DeepCopy()
		app.Spec.Components[1].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"nginx:2"}`)}
		require.Len(t, forbiddenAt(requesterErrs(h, app, reads, tenant)), 1, "inputs come from other components")
	})

	for _, typ := range []string{"addon", "crate"} {
		t.Run("a component whose type a policy sets to "+typ, func(t *testing.T) {
			old := installerApp(installerComponent("c", "webservice", `{"crate":"aws-s3","addon":"fluxcd","version":"1.0.0"}`),
				installerComponent("web", "webservice", `{"image":"nginx"}`))
			old.Spec.Policies = []v1beta1.AppPolicy{typeOverride(typ)}

			relabelled := old.DeepCopy()
			relabelled.Labels = map[string]string{"team": "a"}
			require.Empty(t, requesterErrs(h, relabelled, old, tenant), "metadata only")

			for name, change := range map[string]func(*v1beta1.Application){
				"its properties": func(a *v1beta1.Application) {
					a.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"crate":"other","addon":"other","version":"2.0.0"}`)}
				},
				"another component, which a policy can also target": func(a *v1beta1.Application) {
					a.Spec.Components[1].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"nginx:2"}`)}
				},
			} {
				app := old.DeepCopy()
				change(app)
				require.Len(t, forbiddenAt(requesterErrs(h, app, old, tenant)), 1, name)
			}
		})
	}

	t.Run("an Application that loads a Policy object", func(t *testing.T) {
		po := &v1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: "po", Namespace: "team-a"}, Type: v1alpha1.OverridePolicyType,
			Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"name":"c","properties":{"addon":"other"}}]}`)}}
		h := installerHandler(t, po)
		old := installerApp(installerComponent("c", "addon", `{"addon":"fluxcd"}`), installerComponent("web", "webservice", ""))
		old.Spec.Workflow = &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{
			Name: "d", Type: "deploy", Properties: &runtime.RawExtension{Raw: []byte(`{"policies":["po"]}`)}}}}}
		app := old.DeepCopy()
		app.Labels = map[string]string{"team": "a"}
		require.Len(t, forbiddenAt(requesterErrs(h, app, old, tenant)), 1,
			"the Policy object is read as it is now for the old Application too, so its changes would not show")
	})

	t.Run("adding an installer to an Application without one", func(t *testing.T) {
		old := installerApp(installerComponent("web", "webservice", ""))
		app := old.DeepCopy()
		app.Spec.Components = append(app.Spec.Components, installerComponent("c", "crate", `{"crate":"aws-s3"}`))
		require.Len(t, forbiddenAt(requesterErrs(h, app, old, tenant)), 1)
	})
}

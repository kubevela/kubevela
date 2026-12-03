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

package service

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
)

// componentNamed returns the rendered component called name.
func componentNamed(app map[string]interface{}, name string) map[string]interface{} {
	spec := app["spec"].(map[string]interface{})
	for _, item := range spec["components"].([]interface{}) {
		if comp := item.(map[string]interface{}); comp["name"] == name {
			return comp
		}
	}
	Fail("no component " + name)
	return nil
}

var _ = Describe("the definitions an addon ships", func() {
	crd := pkgaddon.ElementFile{Name: "thing-crd.yaml", Data: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: thing-crd-stand-in\n  namespace: vela-system\n"}
	definition := pkgaddon.ElementFile{Name: "thing.yaml", Data: `apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: thing
spec:
  workload:
    definition:
      apiVersion: example.com/v1
      kind: Thing
  schematic:
    cue:
      template: "output: {}\nparameter: {}"
`}
	outputs := `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: components: []
}
outputs: operator: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: {name: "operator-stand-in", namespace: "vela-system"}
}`

	It("wait for its resources and outputs, which may serve the kinds they name", func() {
		app := renderAddon(pkgaddon.InstallPackage{
			AppCueTemplate: pkgaddon.ElementFile{Data: outputs},
			YAMLTemplates:  []pkgaddon.ElementFile{crd},
			Definitions:    []pkgaddon.ElementFile{definition},
		}, nil)

		Expect(componentNamed(app, "addon-definitions")["dependsOn"]).To(ConsistOf("inline-addon-resources", "addon-auxiliaries"))
	})

	It("wait for nothing when the addon has neither", func() {
		app := renderAddon(pkgaddon.InstallPackage{
			AppTemplate: &v1beta1.Application{},
			Definitions: []pkgaddon.ElementFile{definition},
		}, nil)

		Expect(componentNamed(app, "addon-definitions")).NotTo(HaveKey("dependsOn"))
	})

	It("go ahead of an addon's steps when they are step definitions, and behind them otherwise", func() {
		step := pkgaddon.ElementFile{Name: "note.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: WorkflowStepDefinition\nmetadata:\n  name: note\nspec:\n  schematic:\n    cue:\n      template: \"parameter: {}\"\n"}
		marker := common2.ApplicationComponent{Name: "marker", Type: "k8s-objects", Properties: rawJSON(map[string]interface{}{"objects": []interface{}{}})}
		app := renderAddon(pkgaddon.InstallPackage{
			AppTemplate: &v1beta1.Application{Spec: v1beta1.ApplicationSpec{
				Components: []common2.ApplicationComponent{marker},
				Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{
					{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "apply", Type: "apply-component", Properties: rawJSON(map[string]interface{}{"component": "marker"})}},
					{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "own", Type: "note"}},
				}},
			}},
			Definitions: []pkgaddon.ElementFile{definition, step},
		}, nil)

		steps := workflowSteps(app)
		Expect(stepNames(steps)).To(Equal([]string{"addon-step-definitions", "apply", "own", "addon-definitions"}))
		Expect(appliedComponent(steps[0])).To(Equal("addon-step-definitions"))
		Expect(appliedComponent(steps[3])).To(Equal("addon-definitions"))
	})

	It("keep step definitions out of the wait for resources", func() {
		step := pkgaddon.ElementFile{Name: "note.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: WorkflowStepDefinition\nmetadata:\n  name: note\nspec:\n  schematic:\n    cue:\n      template: \"parameter: {}\"\n"}
		app := renderAddon(pkgaddon.InstallPackage{
			AppTemplate:   &v1beta1.Application{},
			YAMLTemplates: []pkgaddon.ElementFile{crd},
			Definitions:   []pkgaddon.ElementFile{definition, step},
		}, nil)

		Expect(componentNamed(app, "addon-step-definitions")).NotTo(HaveKey("dependsOn"))
		Expect(componentNamed(app, "addon-definitions")["dependsOn"]).To(ConsistOf("inline-addon-resources"))
	})

	It("go behind the steps of an addon that writes its own workflow", func() {
		marker := common2.ApplicationComponent{Name: "marker", Type: "k8s-objects", Properties: rawJSON(map[string]interface{}{"objects": []interface{}{}})}
		app := renderAddon(pkgaddon.InstallPackage{
			AppTemplate: &v1beta1.Application{Spec: v1beta1.ApplicationSpec{
				Components: []common2.ApplicationComponent{marker},
				Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{
					Name: "apply", Type: "apply-component", Properties: rawJSON(map[string]interface{}{"component": "marker"}),
				}}}},
			}},
			YAMLTemplates: []pkgaddon.ElementFile{crd},
			Definitions:   []pkgaddon.ElementFile{definition},
		}, nil)

		Expect(componentNamed(app, "addon-definitions")).NotTo(HaveKey("dependsOn"), "the step order places it")
		Expect(stepNames(workflowSteps(app))).To(Equal([]string{"apply", "addon-definitions"}))
	})
})

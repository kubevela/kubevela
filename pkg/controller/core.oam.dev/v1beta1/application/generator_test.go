/*Copyright 2021 The KubeVela Authors.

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
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	oamcore "github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

var _ = Describe("Test Application workflow generator", func() {
	var namespaceName string
	var ns corev1.Namespace
	var ctx context.Context

	BeforeEach(func() {
		namespaceName = "generate-test-" + strconv.Itoa(time.Now().Second()) + "-" + strconv.Itoa(time.Now().Nanosecond())
		ctx = context.WithValue(context.TODO(), util.AppDefinitionNamespace, namespaceName)
		ns = corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: namespaceName,
			},
		}
		By("Create the Namespace for test")
		Expect(k8sClient.Create(ctx, &ns)).Should(Succeed())

		healthComponentDef := &oamcore.ComponentDefinition{}
		hCDefJson, _ := yaml.YAMLToJSON([]byte(cdDefWithHealthStatusYaml))
		Expect(json.Unmarshal(hCDefJson, healthComponentDef)).Should(BeNil())
		healthComponentDef.Name = "worker-with-health"
		healthComponentDef.Namespace = namespaceName

		By("Create the Component Definition for test")
		Expect(k8sClient.Create(ctx, healthComponentDef)).Should(Succeed())
	})

	AfterEach(func() {
		By("[TEST] Clean up resources after an integration test")
		Expect(k8sClient.Delete(context.TODO(), &ns)).Should(Succeed())
	})

	It("Test generate application workflow with inputs and outputs", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Application",
				APIVersion: "core.oam.dev/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "app-with-input-output",
				Namespace: namespaceName,
			},
			Spec: oamcore.ApplicationSpec{
				Components: []common.ApplicationComponent{
					{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
						Inputs: workflowv1alpha1.StepInputs{
							{
								From:         "message",
								ParameterKey: "properties.enemies",
							},
							{
								From:         "message",
								ParameterKey: "properties.lives",
							},
						},
					},
					{
						Name:       "myweb2",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives": "i am lives","enemies": "empty"}`)},
						Outputs: workflowv1alpha1.StepOutputs{
							{
								Name:      "message",
								ValueFrom: "output.status.conditions[0].message+\",\"+outputs.gameconfig.data.lives",
							},
						},
					},
				},
			},
		}
		af, err := appParser.GenerateAppFile(ctx, app)
		Expect(err).Should(BeNil())
		_, err = af.GeneratePolicyManifests(context.Background())
		Expect(err).Should(BeNil())

		handler, err := NewAppHandler(ctx, reconciler, app)
		Expect(err).Should(Succeed())

		logCtx := monitorContext.NewTraceContext(ctx, "")
		handler.currentAppRev = &oamcore.ApplicationRevision{}
		handler.CheckWorkflowRestart(logCtx, app)

		_, taskRunner, err := handler.GenerateApplicationSteps(logCtx, app, appParser, af)
		Expect(err).To(BeNil())
		Expect(len(taskRunner)).Should(BeEquivalentTo(2))
		Expect(taskRunner[0].Name()).Should(BeEquivalentTo("myweb1"))
		Expect(taskRunner[1].Name()).Should(BeEquivalentTo("myweb2"))
	})

	It("Test generate application workflow without inputs and outputs", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Application",
				APIVersion: "core.oam.dev/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "app-without-input-output",
				Namespace: namespaceName,
			},
			Spec: oamcore.ApplicationSpec{
				Components: []common.ApplicationComponent{
					{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
					},
					{
						Name:       "myweb2",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives": "i am lives","enemies": "empty"}`)},
					},
				},
			},
		}
		af, err := appParser.GenerateAppFile(ctx, app)
		Expect(err).Should(BeNil())
		_, err = af.GeneratePolicyManifests(context.Background())
		Expect(err).Should(BeNil())

		handler, err := NewAppHandler(ctx, reconciler, app)
		Expect(err).Should(Succeed())

		logCtx := monitorContext.NewTraceContext(ctx, "")
		handler.currentAppRev = &oamcore.ApplicationRevision{}
		handler.CheckWorkflowRestart(logCtx, app)
		_, taskRunner, err := handler.GenerateApplicationSteps(logCtx, app, appParser, af)
		Expect(err).To(BeNil())
		Expect(len(taskRunner)).Should(BeEquivalentTo(2))
		Expect(taskRunner[0].Name()).Should(BeEquivalentTo("myweb1"))
		Expect(taskRunner[1].Name()).Should(BeEquivalentTo("myweb2"))
	})

	It("Test generate application workflow with dependsOn", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Application",
				APIVersion: "core.oam.dev/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "app-with-input-output",
				Namespace: namespaceName,
			},
			Spec: oamcore.ApplicationSpec{
				Components: []common.ApplicationComponent{
					{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
					},
					{
						Name:       "myweb2",
						Type:       "worker-with-health",
						DependsOn:  []string{"myweb1"},
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives": "i am lives","enemies": "empty"}`)},
					},
				},
			},
		}
		af, err := appParser.GenerateAppFile(ctx, app)
		Expect(err).Should(BeNil())

		handler, err := NewAppHandler(ctx, reconciler, app)
		Expect(err).Should(Succeed())

		logCtx := monitorContext.NewTraceContext(ctx, "")
		handler.currentAppRev = &oamcore.ApplicationRevision{}
		handler.CheckWorkflowRestart(logCtx, app)
		_, taskRunner, err := handler.GenerateApplicationSteps(logCtx, app, appParser, af)
		Expect(err).To(BeNil())
		Expect(len(taskRunner)).Should(BeEquivalentTo(2))
		Expect(taskRunner[0].Name()).Should(BeEquivalentTo("myweb1"))
		Expect(taskRunner[1].Name()).Should(BeEquivalentTo("myweb2"))
	})

	It("Test generate application workflow with invalid dependsOn", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Application",
				APIVersion: "core.oam.dev/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "app-with-input-output",
				Namespace: namespaceName,
			},
			Spec: oamcore.ApplicationSpec{
				Components: []common.ApplicationComponent{
					{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
					},
					{
						Name:       "myweb2",
						Type:       "worker-with-health",
						DependsOn:  []string{"myweb0"},
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives": "i am lives","enemies": "empty"}`)},
					},
				},
			},
		}
		af, err := appParser.GenerateAppFile(ctx, app)
		Expect(err).Should(BeNil())

		handler, err := NewAppHandler(ctx, reconciler, app)
		Expect(err).Should(Succeed())

		logCtx := monitorContext.NewTraceContext(ctx, "")
		handler.currentAppRev = &oamcore.ApplicationRevision{}
		handler.CheckWorkflowRestart(logCtx, app)
		_, _, err = handler.GenerateApplicationSteps(logCtx, app, appParser, af)
		Expect(err).NotTo(BeNil())
	})

	It("Test generate application workflow with multiple invalid dependsOn", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Application",
				APIVersion: "core.oam.dev/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "app-with-input-output",
				Namespace: namespaceName,
			},
			Spec: oamcore.ApplicationSpec{
				Components: []common.ApplicationComponent{
					{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
					},
					{
						Name:       "myweb2",
						Type:       "worker-with-health",
						DependsOn:  []string{"myweb1", "myweb0", "myweb3"},
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives": "i am lives","enemies": "empty"}`)},
					},
				},
			},
		}
		af, err := appParser.GenerateAppFile(ctx, app)
		Expect(err).Should(BeNil())

		handler, err := NewAppHandler(ctx, reconciler, app)
		Expect(err).Should(Succeed())

		logCtx := monitorContext.NewTraceContext(ctx, "")
		handler.currentAppRev = &oamcore.ApplicationRevision{}
		handler.CheckWorkflowRestart(logCtx, app)
		_, _, err = handler.GenerateApplicationSteps(logCtx, app, appParser, af)
		Expect(err).NotTo(BeNil())
	})

	Context("a step written as builtin-apply-component", func() {
		// builtin-apply-component is the type an apply-component step becomes once its value is
		// built from the Application's components. Written by hand, it is built the same way.
		var generateWith func(name string, workflow *oamcore.Workflow) error
		generate := func(name string, steps []workflowv1alpha1.WorkflowStep) error {
			return generateWith(name, &oamcore.Workflow{Steps: steps})
		}
		generateWith = func(name string, workflow *oamcore.Workflow) error {
			app := &oamcore.Application{
				TypeMeta:   metav1.TypeMeta{Kind: "Application", APIVersion: "core.oam.dev/v1beta1"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespaceName},
				Spec: oamcore.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name:       "myweb1",
						Type:       "worker-with-health",
						Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox"}`)},
					}},
					Workflow: workflow,
				},
			}
			af, err := appParser.GenerateAppFile(ctx, app)
			Expect(err).Should(BeNil())
			handler, err := NewAppHandler(ctx, reconciler, app)
			Expect(err).Should(Succeed())
			handler.currentAppRev = &oamcore.ApplicationRevision{}
			logCtx := monitorContext.NewTraceContext(ctx, "")
			handler.CheckWorkflowRestart(logCtx, app)
			_, _, err = handler.GenerateApplicationSteps(logCtx, app, appParser, af)
			return err
		}
		// A component the Application does not declare, with a patch, and no component name.
		free := &runtime.RawExtension{Raw: []byte(`{"value":{"name":"other","type":"raw","properties":{}},"patch":{"metadata":{"labels":{"x":"y"}}}}`)}
		step := func(name, typ string, props *runtime.RawExtension) workflowv1alpha1.WorkflowStep {
			return workflowv1alpha1.WorkflowStep{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: name, Type: typ, Properties: props}}
		}

		It("is refused without a component the Application declares", func() {
			err := generate("builtin-free-value", []workflowv1alpha1.WorkflowStep{step("s", "builtin-apply-component", free)})
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("component  not found"))
		})

		It("is refused inside a step-group too", func() {
			group := step("g", "step-group", nil)
			group.SubSteps = []workflowv1alpha1.WorkflowStepBase{step("s", "builtin-apply-component", free).WorkflowStepBase}
			err := generate("builtin-free-value-substep", []workflowv1alpha1.WorkflowStep{group})
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("component  not found"))
		})

		It("is refused in the Workflow that spec.workflow.ref names", func() {
			wf := &workflowv1alpha1.Workflow{ObjectMeta: metav1.ObjectMeta{Name: "builtin-free-value-ref", Namespace: namespaceName},
				WorkflowSpec: workflowv1alpha1.WorkflowSpec{Steps: []workflowv1alpha1.WorkflowStep{step("s", "builtin-apply-component", free)}}}
			Expect(k8sClient.Create(ctx, wf)).Should(Succeed())
			err := generateWith("builtin-free-value-ref", &oamcore.Workflow{Ref: wf.Name})
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("component  not found"))
		})

		It("is built from the component it names", func() {
			Expect(generate("builtin-named", []workflowv1alpha1.WorkflowStep{
				step("s", "builtin-apply-component", &runtime.RawExtension{Raw: []byte(`{"component":"myweb1"}`)})})).Should(Succeed())
		})

		It("leaves apply-component as it was", func() {
			Expect(generate("apply-named", []workflowv1alpha1.WorkflowStep{
				step("s", "apply-component", &runtime.RawExtension{Raw: []byte(`{"component":"myweb1"}`)})})).Should(Succeed())
			Expect(generate("apply-unknown", []workflowv1alpha1.WorkflowStep{
				step("s", "apply-component", &runtime.RawExtension{Raw: []byte(`{"component":"nope"}`)})})).Should(HaveOccurred())
		})
	})

	It("Test workflow context contains app labels and annotations", func() {
		app := &oamcore.Application{
			TypeMeta: metav1.TypeMeta{Kind: "Application", APIVersion: "core.oam.dev/v1beta1"},
			ObjectMeta: metav1.ObjectMeta{
				Name:        "app-with-meta",
				Namespace:   namespaceName,
				Labels:      map[string]string{"team": "platform", "env": "prod"},
				Annotations: map[string]string{"description": "meta test", "owner": "sre"},
			},
			Spec: oamcore.ApplicationSpec{Components: []common.ApplicationComponent{}},
		}
		ctxData := generateContextDataFromApp(app, "apprev-with-meta")
		Expect(ctxData.AppLabels).To(Equal(app.Labels))
		Expect(ctxData.AppAnnotations).To(Equal(app.Annotations))
	})

	It("Test workflow context empty labels annotations", func() {
		app := &oamcore.Application{
			TypeMeta:   metav1.TypeMeta{Kind: "Application", APIVersion: "core.oam.dev/v1beta1"},
			ObjectMeta: metav1.ObjectMeta{Name: "app-without-meta", Namespace: namespaceName},
			Spec:       oamcore.ApplicationSpec{Components: []common.ApplicationComponent{}},
		}
		ctxData := generateContextDataFromApp(app, "apprev-without-meta")
		Expect(ctxData.AppLabels).To(BeNil())
		Expect(ctxData.AppAnnotations).To(BeNil())
	})
})

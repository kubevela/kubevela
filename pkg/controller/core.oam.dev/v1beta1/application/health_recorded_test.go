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
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"cuelang.org/go/cue/cuecontext"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/cue/definition/health"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	utilcommon "github.com/oam-dev/kubevela/pkg/utils/common"
	oamprovidertypes "github.com/oam-dev/kubevela/pkg/workflow/providers/types"
)

// getCounter counts the live reads of each object, as Kind/name.
type getCounter struct {
	client.Client
	mu   sync.Mutex
	gets map[string]int
}

func (c *getCounter) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		c.mu.Lock()
		c.gets[u.GetKind()+"/"+key.Name]++
		c.mu.Unlock()
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// healthResult is all a component health check returns, in a comparable form.
type healthResult struct {
	Healthy bool
	Status  *common.ApplicationComponentStatus
	Output  map[string]interface{}
	Outputs []string
	Failed  bool
}

var _ = Describe("Health of applied components", func() {
	var (
		ctx context.Context
		ns  string
		// annotations go on every Application the spec creates.
		annotations map[string]string
	)

	installShipped := func(names ...string) {
		tmpl := regexp.MustCompile(`(?m)^\s*#\{\{.*\}\}\s*$`)
		for _, name := range names {
			raw, err := os.ReadFile(filepath.Join("../../../../../charts/vela-core/definitions", name+".yaml"))
			Expect(err).Should(Succeed(), name)
			u := &unstructured.Unstructured{}
			Expect(yaml.Unmarshal([]byte(tmpl.ReplaceAllString(strings.ReplaceAll(string(raw),
				`'{{ include "systemDefinitionNamespace" . }}'`, ns), "")), &u.Object)).Should(Succeed(), name)
			u.SetNamespace(ns)
			Expect(k8sClient.Create(ctx, u)).Should(Succeed(), name)
		}
	}
	install := func(kind, name, spec string) {
		u := &unstructured.Unstructured{}
		Expect(yaml.Unmarshal([]byte(spec), &u.Object)).Should(Succeed())
		u.SetAPIVersion("core.oam.dev/v1beta1")
		u.SetKind(kind)
		u.SetName(name)
		u.SetNamespace(ns)
		Expect(k8sClient.Create(ctx, u)).Should(Succeed(), name)
	}
	create := func(name, spec string) *v1beta1.Application {
		app := &v1beta1.Application{}
		Expect(yaml.Unmarshal([]byte("spec:\n"+spec), app)).Should(Succeed())
		app.Name, app.Namespace, app.Annotations = name, ns, annotations
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		return app
	}
	get := func(app *v1beta1.Application) *v1beta1.Application {
		out := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), out)).Should(Succeed())
		return out
	}
	reconcileOnce := func(app *v1beta1.Application) {
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		Expect(err).Should(Succeed())
	}
	// settle gives the workloads in namespaces, or in ns, their status.
	settle := func(ready bool, namespaces ...string) {
		if len(namespaces) == 0 {
			namespaces = []string{ns}
		}
		for _, n := range namespaces {
			settleNamespace(ctx, n, ready)
		}
	}
	runToEnd := func(app *v1beta1.Application, namespaces ...string) *v1beta1.Application {
		for i := 0; i < 15; i++ {
			reconcileOnce(app)
			settle(true, namespaces...)
			if got := get(app); got.Status.Phase == common.ApplicationRunning {
				reconcileOnce(app)
				return get(app)
			}
			time.Sleep(200 * time.Millisecond)
		}
		got := get(app)
		Fail(fmt.Sprintf("%s did not run: phase %s, workflow %+v, services %+v", app.Name, got.Status.Phase, got.Status.Workflow, got.Status.Services))
		return nil
	}
	// handlerFor is the handler, appfile and parser a reconcile of app has when
	// it reaches evalStatus.
	handlerFor := func(app *v1beta1.Application, cli client.Client) (*AppHandler, *appfile.Appfile, *appfile.Parser) {
		app = get(app)
		app.SetGroupVersionKind(v1beta1.ApplicationKindVersionKind)
		r := *reconciler
		r.Client = cli
		c := util.SetNamespaceInCtx(ctx, app.Namespace)
		h, err := NewAppHandler(c, &r, app)
		Expect(err).Should(Succeed())
		parser := appfile.NewApplicationParser(cli)
		af, err := parser.GenerateAppFile(c, app)
		Expect(err).Should(Succeed())
		Expect(h.PrepareCurrentAppRevision(c, af)).Should(Succeed())
		Expect(h.FinalizeAndApplyAppRevision(c)).Should(Succeed())
		Expect(h.currentAppRev.Name).Should(Equal(app.Status.LatestRevision.Name))
		h.services = app.Status.Services
		return h, af, parser
	}
	component := func(app *v1beta1.Application, name string) common.ApplicationComponent {
		for _, c := range app.Spec.Components {
			if c.Name == name {
				return c
			}
		}
		Fail("no component " + name)
		return common.ApplicationComponent{}
	}
	result := func(healthy bool, status *common.ApplicationComponentStatus, output *unstructured.Unstructured, outputs []*unstructured.Unstructured, err error) healthResult {
		r := healthResult{Healthy: healthy, Status: status}
		if status != nil {
			sort.Slice(status.Traits, func(i, j int) bool {
				return fmt.Sprint(status.Traits[i]) < fmt.Sprint(status.Traits[j])
			})
		}
		if output != nil {
			r.Output = output.Object
		}
		for _, o := range outputs {
			raw, jsonErr := o.MarshalJSON()
			Expect(jsonErr).Should(Succeed())
			r.Outputs = append(r.Outputs, string(raw))
		}
		sort.Strings(r.Outputs)
		r.Failed = err != nil
		return r
	}
	// expectParity compares the two checks for every placement of app, and
	// expects each to take the path rendered says.
	expectParityOf := func(app *v1beta1.Application, rendered bool) []healthResult {
		GinkgoHelper()
		var out []healthResult
		Expect(app.Status.Services).ShouldNot(BeEmpty())
		for _, svc := range app.Status.Services {
			comp := component(app, svc.Name)
			h, af, parser := handlerFor(app, k8sClient)
			want := result(h.checkComponentHealth(parser, af)(ctx, comp, nil, svc.Cluster, svc.Namespace))
			h, af, parser = handlerFor(app, k8sClient)
			got := result(h.checkAppliedComponentHealth(parser, af)(ctx, comp, nil, svc.Cluster, svc.Namespace))
			Expect(got).Should(Equal(want), svc.Name)
			h, af, parser = handlerFor(app, k8sClient)
			_, ok := h.appliedComponent(ctx, parser, af, comp, nil, svc.Cluster, svc.Namespace)
			Expect(!ok).Should(Equal(rendered), "%s rendered", svc.Name)
			out = append(out, got)
		}
		return out
	}

	expectParity := func(app *v1beta1.Application, rendered bool) []healthResult {
		GinkgoHelper()
		return expectParityOf(get(app), rendered)
	}

	BeforeEach(func() {
		ctx = context.Background()
		annotations = nil
		ns = randomNamespaceName("health-applied")
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).Should(Succeed())
	})
	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &v1beta1.Application{}, client.InNamespace(ns))).Should(Succeed())
	})

	DescribeTable("is the same without a render, for shipped definitions",
		func(definitions []string, spec string) {
			installShipped(definitions...)
			app := runToEnd(create("app", spec))
			By("healthy")
			for _, r := range expectParity(app, false) {
				Expect(r.Failed).Should(BeFalse())
				Expect(r.Status).ShouldNot(BeNil())
				Expect(r.Healthy).Should(BeTrue())
			}
			By("with nothing ready")
			settle(false)
			expectParity(app, false)
			By("once the status says so")
			reconcileOnce(app)
			expectParity(app, false)
			By("ready again")
			settle(true)
			expectParity(app, false)
		},
		Entry("webservice exposing a port", []string{"webservice"}, `
  components:
  - {name: web, type: webservice, properties: {image: nginx, ports: [{port: 80, expose: true}], exposeType: ClusterIP}}`),
		Entry("worker", []string{"worker"}, `
  components:
  - {name: work, type: worker, properties: {image: busybox}}`),
		Entry("daemon", []string{"daemon"}, `
  components:
  - {name: agent, type: daemon, properties: {image: busybox}}`),
		Entry("statefulset", []string{"statefulset"}, `
  components:
  - {name: db, type: statefulset, properties: {image: postgres, ports: [{port: 5432, expose: true}]}}`),
		Entry("task", []string{"task"}, `
  components:
  - {name: job, type: task, properties: {image: busybox, cmd: [ls]}}`),
		Entry("cron-task, with no health policy", []string{"cron-task"}, `
  components:
  - {name: cron, type: cron-task, properties: {image: busybox, cmd: [ls], schedule: "* * * * *"}}`),
		Entry("k8s-objects, with several objects", []string{"k8s-objects"}, `
  components:
  - name: raw
    type: k8s-objects
    properties:
      objects:
      - {apiVersion: v1, kind: ConfigMap, metadata: {name: one}, data: {a: b}}
      - {apiVersion: v1, kind: ConfigMap, metadata: {name: two}, data: {c: d}}
      - {apiVersion: v1, kind: Secret, metadata: {name: three}}`),
		Entry("traits that patch the workload", []string{"webservice", "scaler", "sidecar", "labels"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: scaler, properties: {replicas: 3}}
    - {type: sidecar, properties: {name: side, image: busybox}}
    - {type: labels, properties: {team: a}}`),
		Entry("gateway, with outputs, health and status", []string{"webservice", "gateway"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}`),
		Entry("two gateways on one component", []string{"webservice", "gateway"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {name: a, domain: a.example.com, http: {"/": 80}}}
    - {type: gateway, properties: {name: b, domain: b.example.com, http: {"/": 81}}}`),
		Entry("expose, applied after dispatch", []string{"webservice", "expose"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: expose, properties: {port: [80]}}`),
		Entry("storage and hpa", []string{"webservice", "storage", "hpa"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: hpa, properties: {min: 1, max: 3}}
    - type: storage
      properties:
        configMap: [{name: cm, mountPath: /cm, data: {k: v}}]
        pvc: [{name: vol, mountPath: /vol, resources: {requests: {storage: 1Gi}}}]`),
		Entry("several components", []string{"webservice", "worker", "gateway"}, `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}
  - {name: work, type: worker, properties: {image: busybox}}`),
	)

	It("reads each applied object once in evalStatus, and the workload is not rendered to find it", func() {
		installShipped("webservice", "gateway")
		app := runToEnd(create("app", `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}`))
		counter := &getCounter{Client: k8sClient, gets: map[string]int{}}
		h, af, parser := handlerFor(app, counter)
		clear(counter.gets)
		Expect(evalStatus(monitorContext.NewTraceContext(ctx, ""), h, af, parser)).Should(BeTrue())
		Expect(counter.gets).Should(Equal(map[string]int{"Deployment/web": 1, "Service/web": 1, "Ingress/web": 1}))
	})

	const simple = `
  components:
  - {name: web, type: webservice, properties: {image: nginx}}`

	DescribeTable("renders what the resource tracker does not account for, with the same result",
		func(setUp func(), spec string) {
			setUp()
			app := runToEnd(create("app", spec))
			expectParity(app, true)
			settle(false)
			expectParity(app, true)
		},
		Entry("a component reading a source", func() {
			installShipped("webservice", "configmap-local")
			Expect(k8sClient.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: ns}, Data: map[string]string{"image": "nginx"}})).Should(Succeed())
		}, `
  sources:
  - {name: cfg, type: configmap-local, properties: {name: cfg}}
  components:
  - {name: web, type: webservice, properties: {image: nginx}}`),
		Entry("an apply-once policy, which records no manifest", func() { installShipped("webservice") }, simple+`
  policies:
  - {name: once, type: apply-once, properties: {enable: true}}`),
		Entry("a control plane only trait", func() {
			installShipped("webservice")
			install("TraitDefinition", "hub-only", `
spec:
  controlPlaneOnly: true
  schematic: {cue: {template: "outputs: note: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name}\nparameter: {}"}}`)
		}, `
  components:
  - {name: web, type: webservice, properties: {image: nginx}, traits: [{type: hub-only}]}`),
		Entry("an output in a namespace of its own", func() {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other-" + ns,
				Annotations: map[string]string{"definition.oam.dev/writable-from": ns}}})).Should(Succeed())
			install("ComponentDefinition", "spread", `
spec:
  workload: {type: autodetects.core.oam.dev}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name}\noutputs: other: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: {name: context.name, namespace: \"other-\" + context.namespace}}\nparameter: {}"}}`)
		}, `
  components:
  - {name: spread, type: spread}`),
	)

	It("renders a Terraform component", func() {
		install("ComponentDefinition", "bucket", `
spec:
  workload: {definition: {apiVersion: terraform.core.oam.dev/v1beta2, kind: Configuration}}
  schematic: {terraform: {configuration: "terraform {}"}}`)
		app := create("app", `
  components:
  - {name: bucket, type: bucket, properties: {}}`)
		for i := 0; i < 4; i++ {
			_, _ = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
			time.Sleep(200 * time.Millisecond)
		}
		expectParity(app, true)
	})

	It("evaluates a component whose workload a trait manages", func() {
		installShipped("webservice")
		install("TraitDefinition", "manages", `
spec:
  manageWorkload: true
  status: {healthPolicy: "isHealth: context.outputs.stand.data.k == \"v\""}
  schematic: {cue: {template: "outputs: stand: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name, data: k: \"v\"}\nparameter: {}"}}`)
		app := create("app", `
  components:
  - {name: web, type: webservice, properties: {image: nginx}, traits: [{type: manages}]}`)
		for i := 0; i < 5; i++ {
			reconcileOnce(app)
			time.Sleep(200 * time.Millisecond)
		}
		Expect(get(app).Status.Workflow.Finished).Should(BeTrue())
		r := expectParity(app, false)
		Expect(r[0].Status.Traits[0].Healthy).Should(BeTrue())
	})

	It("finds an unnamed output by the name it was applied under", func() {
		installShipped("webservice")
		install("TraitDefinition", "unnamed", `
spec:
  status:
    healthPolicy: 'isHealth: context.outputs.a.data.k == "a" && context.outputs.b.data.k == "b"'
    customStatus: 'message: "\(context.outputs.a.data.k)\(context.outputs.b.data.k)"'
  schematic:
    cue:
      template: |
        outputs: a: {apiVersion: "v1", kind: "ConfigMap", data: k: "a"}
        outputs: b: {apiVersion: "v1", kind: "ConfigMap", data: k: "b"}
        parameter: {}`)
		app := runToEnd(create("app", `
  components:
  - {name: web, type: webservice, properties: {image: nginx}, traits: [{type: unnamed}]}`))
		r := expectParity(app, false)
		Expect(r[0].Healthy).Should(BeTrue())
		Expect(r[0].Status.Traits[0].Message).Should(Equal("ab"))
	})

	It("renders for a workflow's patch", func() {
		installShipped("webservice")
		app := runToEnd(create("app", simple))
		h, af, parser := handlerFor(app, k8sClient)
		patch := cuecontext.New().CompileString("{}")
		_, ok := h.appliedComponent(ctx, parser, af, component(app, "web"), &patch, "", ns)
		Expect(ok).Should(BeFalse())
	})

	It("reports a recorded object that is gone as the render does", func() {
		installShipped("webservice")
		app := runToEnd(create("app", simple))
		Expect(k8sClient.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns}})).Should(Succeed())
		r := expectParity(app, false)
		Expect(r[0].Failed).Should(BeTrue())
		Expect(r[0].Status).Should(BeNil())
	})

	It("turns with the live objects, with no new revision", func() {
		installShipped("webservice")
		app := runToEnd(create("app", simple))
		revision := get(app).Status.LatestRevision.Name
		settle(false)
		reconcileOnce(app)
		Expect(get(app).Status.Phase).Should(Equal(common.ApplicationUnhealthy))
		Expect(get(app).Status.Services[0].Message).Should(Equal("Ready:0/1"))
		settle(true)
		reconcileOnce(app)
		Expect(get(app).Status.Phase).Should(Equal(common.ApplicationRunning))
		Expect(get(app).Status.LatestRevision.Name).Should(Equal(revision))
	})

	It("judges a new revision on what it applied, and drops what it no longer has", func() {
		installShipped("webservice", "gateway", "scaler")
		app := runToEnd(create("app", `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}`))
		got := get(app)
		got.Spec.Components[0].Traits[0].Type = "scaler"
		got.Spec.Components[0].Traits[0].Properties.Raw = []byte(`{"replicas":2}`)
		Expect(k8sClient.Update(ctx, got)).Should(Succeed())
		runToEnd(app)
		Expect(get(app).Status.LatestRevision.Revision).Should(Equal(int64(2)))
		r := expectParity(app, false)
		Expect(r[0].Status.Message).Should(Equal("Ready:2/2"))
		Expect(r[0].Status.Traits).Should(HaveLen(1))
	})

	It("renders while the tracker holds an object of an earlier revision", func() {
		installShipped("k8s-objects", "webservice")
		install("ComponentDefinition", "named", `
spec:
  workload: {type: autodetects.core.oam.dev}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name}\noutputs: extra: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: parameter.extra}\nparameter: extra: string"}}`)
		app := runToEnd(create("app", `
  components:
  - {name: c, type: named, properties: {extra: first}}
  policies:
  - name: keep
    type: garbage-collect
    properties: {rules: [{selector: {componentNames: [c]}, strategy: onAppDelete}]}`))
		expectParity(app, false)
		got := get(app)
		got.Spec.Components[0].Properties.Raw = []byte(`{"extra":"second"}`)
		Expect(k8sClient.Update(ctx, got)).Should(Succeed())
		runToEnd(app)
		r := expectParity(app, true)
		Expect(r[0].Outputs).Should(HaveLen(1))
		Expect(r[0].Outputs[0]).Should(ContainSubstring(`"name":"second"`))
	})

	It("keeps to each placement's own objects", func() {
		installShipped("webservice", "gateway", "deploy")
		target := func(name string) string {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name + ns}})).Should(Succeed())
			return name + ns
		}
		one, two := target("one-"), target("two-")
		app := create("app", fmt.Sprintf(`
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}
  policies:
  - {name: one, type: topology, properties: {clusters: [local], namespace: %s}}`, one))
		app = runToEnd(app, one)
		Expect(app.Status.Services).Should(HaveLen(1))
		Expect(app.Status.Services[0].Namespace).Should(Equal(one))
		expectParity(app, false)

		By("two namespaces on one cluster: an entry in the other could be either's, so both render")
		app.Spec.Policies = append(app.Spec.Policies, v1beta1.AppPolicy{Name: "two", Type: "topology",
			Properties: &runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"clusters":["local"],"namespace":%q}`, two))}})
		Expect(k8sClient.Update(ctx, app)).Should(Succeed())
		app = runToEnd(app, one, two)
		Expect(app.Status.Services).Should(HaveLen(2))
		settle(false, one)
		r := expectParity(app, true)
		Expect(r[0].Healthy).ShouldNot(Equal(r[1].Healthy))
	})

	It("renders replicated components", func() {
		installShipped("deploy")
		install("ComponentDefinition", "replicated", `
spec:
  workload: {type: autodetects.core.oam.dev}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name + \"-\" + context.replicaKey}\nparameter: {}"}}`)
		app := runToEnd(create("app", `
  components:
  - {name: c, type: replicated}
  policies:
  - {name: here, type: topology, properties: {clusters: [local]}}
  - {name: reps, type: replication, properties: {keys: [a, b], selector: [c]}}
  workflow:
    steps:
    - {name: deploy, type: deploy, properties: {policies: [here, reps]}}`))
		expectParity(app, true)
	})

	It("renders a component that reads another, and not one with other expressions", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set("EnableCelExpressions=true")).Should(Succeed())
		DeferCleanup(func() {
			Expect(utilfeature.DefaultMutableFeatureGate.Set("EnableCelExpressions=false")).Should(Succeed())
		})
		annotations = map[string]string{"app.oam.dev/cel-expressions": "true"}
		installShipped("webservice", "k8s-objects")
		app := runToEnd(create("app", `
  components:
  - {name: web, type: webservice, properties: {image: nginx}}
  - {name: named, type: webservice, properties: {image: nginx, env: [{name: APP, value: "$(context.appName)"}]}}
  - {name: reader, type: webservice, properties: {image: nginx, env: [{name: PEER, value: "$(component.web.output.metadata.name)"}]}}`))
		for name, rendered := range map[string]bool{"web": false, "named": false, "reader": true} {
			only := app.DeepCopy()
			only.Status.Services = nil
			for _, svc := range app.Status.Services {
				if svc.Name == name {
					only.Status.Services = append(only.Status.Services, svc)
				}
			}
			expectParityOf(only, rendered)
		}
	})

	DescribeTable("renders a component the workflow gives values to, and not the one beside it",
		func(inputs, workflow string) {
			installShipped("k8s-objects")
			install("ComponentDefinition", "fed", `
spec:
  workload: {type: autodetects.core.oam.dev}
  status: {healthPolicy: "isHealth: context.output.data.v == parameter.v"}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name, data: v: parameter.v}\nparameter: v: string"}}`)
			app := runToEnd(create("app", `
  components:
  - name: from
    type: k8s-objects
    properties: {objects: [{apiVersion: v1, kind: ConfigMap, metadata: {name: from}, data: {v: x}}]}
    outputs: [{name: v, valueFrom: output.data.v}]
  - name: fed
    type: fed
    properties: {}`+inputs+workflow))
			reconcileOnce(app)
			app = get(app)
			Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
			Expect(app.Status.Services).Should(HaveLen(2))
			for _, svc := range app.Status.Services {
				h, af, parser := handlerFor(app, k8sClient)
				_, ok := h.appliedComponent(ctx, parser, af, component(app, svc.Name), nil, svc.Cluster, svc.Namespace)
				Expect(ok).Should(Equal(svc.Name == "from"), svc.Name)
			}
		},
		Entry("through its own inputs", `
    inputs: [{from: v, parameterKey: v}]`, ""),
		Entry("through the inputs of the step that applies it", "", `
  workflow:
    steps:
    - {name: a, type: apply-component, properties: {component: from}}
    - {name: b, type: apply-component, dependsOn: [a], properties: {component: fed}, inputs: [{from: v, parameterKey: v}]}`),
		Entry("through the inputs of a sub-step", "", `
  workflow:
    steps:
    - {name: a, type: apply-component, properties: {component: from}}
    - name: g
      type: step-group
      dependsOn: [a]
      subSteps:
      - {name: b, type: apply-component, properties: {component: fed}, inputs: [{from: v, parameterKey: v}]}`),
	)

	It("renders a component an override policy patches, when its health reads parameters", func() {
		installShipped("webservice", "deploy")
		install("ComponentDefinition", "reads", `
spec:
  workload: {type: autodetects.core.oam.dev}
  status: {healthPolicy: "isHealth: context.output.data.v == parameter.v"}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name, data: v: parameter.v}\nparameter: v: string"}}`)
		app := runToEnd(create("app", `
  components:
  - {name: reads, type: reads, properties: {}}
  - {name: web, type: webservice, properties: {image: nginx}}
  policies:
  - {name: here, type: topology, properties: {clusters: [local]}}
  - {name: patch, type: override, properties: {components: [{name: reads, properties: {v: x}}, {name: web, properties: {cpu: "0.1"}}]}}
  workflow:
    steps:
    - {name: deploy, type: deploy, properties: {policies: [here, patch]}}`))
		reconcileOnce(app)
		app = get(app)
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		for _, svc := range app.Status.Services {
			h, af, parser := handlerFor(app, k8sClient)
			_, ok := h.appliedComponent(ctx, parser, af, component(app, svc.Name), nil, svc.Cluster, svc.Namespace)
			Expect(ok).Should(Equal(svc.Name == "web"), svc.Name)
		}
	})

	It("renders a component a custom step applies with properties of its own, when its health reads parameters", func() {
		install("ComponentDefinition", "reads", `
spec:
  workload: {type: autodetects.core.oam.dev}
  status: {healthPolicy: "isHealth: context.output.data.v == parameter.v"}
  schematic: {cue: {template: "output: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name, data: v: parameter.v}\nparameter: v: string"}}`)
		install("WorkflowStepDefinition", "patched", `
spec:
  schematic: {cue: {template: "import \"vela/op\"\nload: op.#Load\napply: op.#ApplyComponent & {value: {name: \"reads\", type: \"reads\", properties: v: \"x\"}, waitHealthy: false}\nparameter: {}"}}`)
		app := runToEnd(create("app", `
  components:
  - {name: reads, type: reads, properties: {}}
  workflow:
    steps:
    - {name: go, type: patched}`))
		reconcileOnce(app)
		app = get(app)
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning), "%+v", app.Status.Services)
		Expect(app.Status.Services).Should(HaveLen(1))
	})

	It("does not render for an override policy that only selects", func() {
		installShipped("webservice", "gateway", "deploy")
		app := runToEnd(create("app", `
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits:
    - {type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}
  policies:
  - {name: here, type: topology, properties: {clusters: [local]}}
  - {name: only, type: override, properties: {selector: [web]}}
  workflow:
    steps:
    - {name: deploy, type: deploy, properties: {policies: [here, only]}}`))
		expectParity(app, false)
	})

	It("leaves a component alone while its post-dispatch trait is still to be applied", func() {
		installShipped("webservice")
		install("TraitDefinition", "later", `
spec:
  stage: PostDispatch
  schematic: {cue: {template: "outputs: note: {apiVersion: \"v1\", kind: \"ConfigMap\", metadata: name: context.name}\nparameter: {}"}}`)
		app := runToEnd(create("app", `
  components:
  - {name: web, type: webservice, properties: {image: nginx}, traits: [{type: later}]}`))
		expectParity(app, false)
		By("with nothing recorded for the trait")
		h, af, parser := handlerFor(app, k8sClient)
		h.resourceKeeper = withoutTrait{h.resourceKeeper, "later"}
		_, ok := h.appliedComponent(ctx, parser, af, component(app, "web"), nil, "", ns)
		Expect(ok).Should(BeFalse())
	})
})

// settleNamespace gives a namespace's workloads the status a cluster would: all
// ready, or none.
func settleNamespace(ctx context.Context, namespace string, ready bool) {
	n := func(want int32) int32 {
		if ready {
			return want
		}
		return 0
	}
	deployments, sets, daemons, jobs, ingresses := &appsv1.DeploymentList{}, &appsv1.StatefulSetList{}, &appsv1.DaemonSetList{}, &batchv1.JobList{}, &networkingv1.IngressList{}
	for _, l := range []client.ObjectList{deployments, sets, daemons, jobs, ingresses} {
		Expect(k8sClient.List(ctx, l, client.InNamespace(namespace))).Should(Succeed())
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		want := *d.Spec.Replicas
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: want, UpdatedReplicas: want, ReadyReplicas: n(want), AvailableReplicas: n(want)}
		Expect(k8sClient.Status().Update(ctx, d)).Should(Succeed())
	}
	for i := range sets.Items {
		s := &sets.Items[i]
		want := *s.Spec.Replicas
		s.Status = appsv1.StatefulSetStatus{ObservedGeneration: s.Generation, Replicas: want, UpdatedReplicas: want, ReadyReplicas: n(want), CurrentReplicas: want, AvailableReplicas: n(want)}
		Expect(k8sClient.Status().Update(ctx, s)).Should(Succeed())
	}
	for i := range daemons.Items {
		d := &daemons.Items[i]
		d.Status = appsv1.DaemonSetStatus{ObservedGeneration: d.Generation, DesiredNumberScheduled: 2, CurrentNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: n(2), NumberAvailable: n(2)}
		Expect(k8sClient.Status().Update(ctx, d)).Should(Succeed())
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !ready && j.Status.Succeeded > 0 {
			// The API server refuses to lower a Job's succeeded count.
			again := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: j.Name, Namespace: j.Namespace, Labels: j.Labels, Annotations: j.Annotations, OwnerReferences: j.OwnerReferences}, Spec: j.Spec}
			again.Spec.Selector = nil
			for _, l := range []string{"controller-uid", "job-name", batchv1.ControllerUidLabel, batchv1.JobNameLabel} {
				delete(again.Spec.Template.Labels, l)
				delete(again.Labels, l)
			}
			Expect(k8sClient.Delete(ctx, j, client.PropagationPolicy(metav1.DeletePropagationBackground))).Should(Succeed())
			Expect(k8sClient.Create(ctx, again)).Should(Succeed())
			j = again
		}
		j.Status = batchv1.JobStatus{Succeeded: n(1), Active: 1 - n(1)}
		Expect(k8sClient.Status().Update(ctx, j)).Should(Succeed())
	}
	for i := range ingresses.Items {
		ingresses.Items[i].Status = networkingv1.IngressStatus{}
		if ready {
			ingresses.Items[i].Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{IP: "10.0.0.1"}}
		}
		Expect(k8sClient.Status().Update(ctx, &ingresses.Items[i])).Should(Succeed())
	}
}

// withoutTrait is a keeper with nothing recorded for one trait type.
type withoutTrait struct {
	resourcekeeper.ResourceKeeper
	trait string
}

func (k withoutTrait) ComponentManifestLabels(component string) (out []resourcekeeper.LabelledResource) {
	for _, r := range k.ResourceKeeper.ComponentManifestLabels(component) {
		if r.Trait != k.trait {
			out = append(out, r)
		}
	}
	return out
}

func TestAppliedObjects(t *testing.T) {
	resource := func(name, trait, output string, change ...func(*resourcekeeper.LabelledResource)) resourcekeeper.LabelledResource {
		r := resourcekeeper.LabelledResource{Labels: map[string]string{oam.LabelAppRevision: "app-v2", oam.TraitResource: output}}
		r.Name, r.Namespace, r.Component, r.Trait = name, "ns", "web", trait
		for _, c := range change {
			c(&r)
		}
		return r
	}
	on := func(cluster string) func(*resourcekeeper.LabelledResource) {
		return func(r *resourcekeeper.LabelledResource) { r.Cluster = cluster }
	}
	in := func(namespace string) func(*resourcekeeper.LabelledResource) {
		return func(r *resourcekeeper.LabelledResource) { r.Namespace = namespace }
	}
	label := func(k, v string) func(*resourcekeeper.LabelledResource) {
		return func(r *resourcekeeper.LabelledResource) { r.Labels[k] = v }
	}
	workload := resource("web", "", "")
	for name, tc := range map[string]struct {
		recorded []resourcekeeper.LabelledResource
		managed  bool // a trait manages the workload
		want     []string
	}{
		"a workload and its outputs": {[]resourcekeeper.LabelledResource{workload, resource("svc", "AuxiliaryWorkload", "service"), resource("ing", "gateway", "ingress")}, false,
			[]string{"workload web", "AuxiliaryWorkload/service svc", "gateway/ingress ing"}},
		"the same output name under two types": {[]resourcekeeper.LabelledResource{workload, resource("a", "AuxiliaryWorkload", "service"), resource("b", "gateway", "service")}, false,
			[]string{"workload web", "AuxiliaryWorkload/service a", "gateway/service b"}},
		"a cluster-scoped output":             {[]resourcekeeper.LabelledResource{workload, resource("pv", "gateway", "pv", in(""))}, false, []string{"workload web", "gateway/pv pv"}},
		"the hub under either name":           {[]resourcekeeper.LabelledResource{resource("web", "", "", on("local"))}, false, []string{"workload web"}},
		"objects of a placement elsewhere":    {[]resourcekeeper.LabelledResource{workload, resource("web", "", "", on("east"), in("far"))}, false, []string{"workload web"}},
		"a managed workload":                  {[]resourcekeeper.LabelledResource{resource("ing", "gateway", "ingress")}, true, []string{"gateway/ingress ing"}},
		"nothing recorded":                    {nil, false, nil},
		"no workload":                         {[]resourcekeeper.LabelledResource{resource("ing", "gateway", "ingress")}, false, nil},
		"two workloads":                       {[]resourcekeeper.LabelledResource{workload, resource("old", "", "")}, false, nil},
		"an output on a cluster it is not on": {[]resourcekeeper.LabelledResource{workload, resource("ing", "gateway", "ingress", on("west"))}, false, nil},
		"an output in another namespace":      {[]resourcekeeper.LabelledResource{workload, resource("ing", "gateway", "ingress", in("other"))}, false, nil},
		"an output of an earlier revision":    {[]resourcekeeper.LabelledResource{workload, resource("ing", "gateway", "ingress", label(oam.LabelAppRevision, "app-v1"))}, false, nil},
		"an output with no manifest":          {[]resourcekeeper.LabelledResource{workload, resource("ing", "gateway", "ingress", func(r *resourcekeeper.LabelledResource) { r.Labels = nil })}, false, nil},
		"a replica":                           {[]resourcekeeper.LabelledResource{resource("web", "", "", label(oam.LabelReplicaKey, "a"))}, false, nil},
		"an output of a trait it lacks":       {[]resourcekeeper.LabelledResource{workload, resource("x", "gone", "x")}, false, nil},
		"two outputs of one name":             {[]resourcekeeper.LabelledResource{workload, resource("a", "gateway", "ingress"), resource("b", "gateway", "ingress")}, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := &AppHandler{
				resourceKeeper: recordedKeeper{recorded: tc.recorded},
				currentAppRev:  &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v2"}},
				services:       []common.ApplicationComponentStatus{{Name: "web", Namespace: "ns"}, {Name: "web", Namespace: "far", Cluster: "east"}, {Name: "db", Cluster: "west"}},
			}
			gateway := &appfile.Trait{Name: "gateway", FullTemplate: &appfile.Template{TraitDefinition: &v1beta1.TraitDefinition{}}}
			wl := &appfile.Component{Name: "web", Traits: []*appfile.Trait{gateway}, SkipApplyWorkload: tc.managed}
			workload, outputs, ok := h.appliedObjects(wl, wl.Traits, "", "ns")
			require.Equal(t, tc.want != nil, ok)
			var got []string
			if workload != nil {
				u, err := workload.Unstructured()
				require.NoError(t, err)
				require.True(t, workload.IsBase())
				got = append(got, "workload "+u.GetName())
			}
			for _, o := range outputs {
				u, err := o.Ins.Unstructured()
				require.NoError(t, err)
				got = append(got, o.Type+"/"+o.Name+" "+u.GetName())
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// recordedKeeper is a keeper with the given resources recorded for a component.
type recordedKeeper struct {
	resourcekeeper.ResourceKeeper
	recorded []resourcekeeper.LabelledResource
}

func (k recordedKeeper) ComponentManifestLabels(string) []resourcekeeper.LabelledResource {
	return k.recorded
}

func TestAppliedWithOtherParameters(t *testing.T) {
	step := func(typ, properties string, inputs int, subSteps ...wfTypesv1alpha1.WorkflowStepBase) wfTypesv1alpha1.WorkflowStep {
		s := wfTypesv1alpha1.WorkflowStep{SubSteps: subSteps}
		s.Type, s.Inputs = typ, make(wfTypesv1alpha1.StepInputs, inputs)
		if properties != "" {
			s.Properties = &runtime.RawExtension{Raw: []byte(properties)}
		}
		return s
	}
	policy := func(typ, properties string) *appfile.Appfile {
		p := v1beta1.AppPolicy{Name: "p", Type: typ}
		if properties != "" {
			p.Properties = &runtime.RawExtension{Raw: []byte(properties)}
		}
		return &appfile.Appfile{Policies: []v1beta1.AppPolicy{p}}
	}
	steps := func(s ...wfTypesv1alpha1.WorkflowStep) *appfile.Appfile { return &appfile.Appfile{WorkflowSteps: s} }
	perItem := step("apply-component", `{"component":"web"}`, 0)
	perItem.ForEach = &wfTypesv1alpha1.ForEach{}
	web := common.ApplicationComponent{Name: "web"}
	for name, tc := range map[string]struct {
		comp common.ApplicationComponent
		af   *appfile.Appfile
		want bool
	}{
		"nothing feeds it":                     {web, steps(step("apply-component", `{"component":"web"}`, 0), step("suspend", "", 0)), false},
		"its own inputs":                       {common.ApplicationComponent{Name: "web", Inputs: make(wfTypesv1alpha1.StepInputs, 1)}, steps(), true},
		"inputs of the step applying it":       {web, steps(step("apply-component", `{"component":"web"}`, 1)), true},
		"inputs of a step applying another":    {web, steps(step("apply-component", `{"component":"db"}`, 1)), false},
		"inputs of an unreadable step":         {web, steps(step("apply-component", `{"component":`, 1)), true},
		"inputs of a step naming no component": {web, steps(step("apply-component", `{}`, 1)), true},
		"inputs of a step with no properties":  {web, steps(step("apply-component", "", 1)), true},
		"another type of step, with no inputs": {web, steps(step("custom", "", 0)), true},
		"another type of sub-step":             {web, steps(step("step-group", "", 0, step("custom", "", 0).WorkflowStepBase)), true},
		"steps that apply it as written":       {web, steps(step("deploy", "", 0), step("step-group", "", 0, step("builtin-apply-component", `{"component":"web"}`, 0).WorkflowStepBase)), false},
		"inputs of a deploy step":              {web, steps(step("deploy", "", 1)), true},
		"inputs of a sub-step":                 {web, steps(step("step-group", "", 0, step("apply-component", `{"component":"web"}`, 1).WorkflowStepBase)), true},
		"a step run per item":                  {web, steps(perItem), true},
		"an override that patches":             {web, policy("override", `{"components":[{"name":"web"}]}`), true},
		"an override that only selects":        {web, policy("override", `{"selector":["web"]}`), false},
		"an override with no properties":       {web, policy("override", ""), false},
		"an unreadable override":               {web, policy("override", `{"components":`), true},
		"another policy":                       {web, policy("topology", `{"components":[{"name":"web"}]}`), false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, appliedWithOtherParameters(tc.comp, tc.af))
		})
	}
}

func TestHealthReadsParameters(t *testing.T) {
	template := func(isHealth, custom, details string, ancestors ...health.Snippets) *appfile.Template {
		return &appfile.Template{Health: isHealth, CustomStatus: custom, Details: details, AncestorStatus: ancestors}
	}
	reads := "parameter.v"
	for name, tc := range map[string]struct {
		wl   *appfile.Component
		want bool
	}{
		"no template": {&appfile.Component{}, false},
		"none":        {&appfile.Component{FullTemplate: template("isHealth: true", "", "")}, false},
		"health":      {&appfile.Component{FullTemplate: template(reads, "", "")}, true},
		"message":     {&appfile.Component{FullTemplate: template("", reads, "")}, true},
		"details":     {&appfile.Component{FullTemplate: template("", "", reads)}, true},
		"inherited":   {&appfile.Component{FullTemplate: template("", "", "", health.Snippets{Health: reads})}, true},
		"a trait's":   {&appfile.Component{FullTemplate: template("", "", ""), Traits: []*appfile.Trait{{FullTemplate: template(reads, "", "")}}}, true},
	} {
		t.Run(name, func(t *testing.T) { require.Equal(t, tc.want, healthReadsParameters(tc.wl)) })
	}
}

func (k recordedKeeper) ContainsResources([]*unstructured.Unstructured) bool { return true }

// BenchmarkAppliedComponentHealth is the health check of one running webservice
// with a gateway, by a render and from the resource tracker's record.
func BenchmarkAppliedComponentHealth(b *testing.B) {
	ctx := util.SetNamespaceInCtx(context.Background(), "ns")
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "ns"}}
	rev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{"webservice": {}}
	rev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{"gateway": {}}
	tmpl := regexp.MustCompile(`(?m)^\s*(#\{\{.*\}\}|namespace: .*\{\{.*)\s*$`)
	for name, def := range map[string]client.Object{"webservice": rev.Spec.ComponentDefinitions["webservice"], "gateway": rev.Spec.TraitDefinitions["gateway"]} {
		raw, err := os.ReadFile(filepath.Join("../../../../../charts/vela-core/definitions", name+".yaml"))
		require.NoError(b, err)
		require.NoError(b, yaml.Unmarshal(tmpl.ReplaceAll(raw, nil), def))
	}
	app := &v1beta1.Application{}
	require.NoError(b, yaml.Unmarshal([]byte(`
metadata: {name: app, namespace: ns}
spec:
  components:
  - name: web
    type: webservice
    properties: {image: nginx}
    traits: [{type: gateway, properties: {domain: a.example.com, http: {"/": 80}}}]`), app))
	rev.Spec.Application = *app

	cli := fake.NewClientBuilder().WithScheme(utilcommon.Scheme).Build()
	parser := appfile.NewApplicationParser(cli)
	af := &appfile.Appfile{Name: app.Name, Namespace: app.Namespace, AppRevisionName: rev.Name}
	h := &AppHandler{Client: cli, app: app, currentAppRev: rev}
	comp := app.Spec.Components[0]

	_, manifest, err := h.prepareWorkloadAndManifests(ctx, parser, comp, nil, af)
	require.NoError(b, err)
	workload, traits, err := renderComponentsAndTraits(manifest, rev, "", "ns")
	require.NoError(b, err)
	keeper := recordedKeeper{}
	for _, o := range append([]*unstructured.Unstructured{workload}, traits...) {
		r := resourcekeeper.LabelledResource{Labels: o.GetLabels()}
		r.APIVersion, r.Kind, r.Name, r.Namespace = o.GetAPIVersion(), o.GetKind(), o.GetName(), o.GetNamespace()
		r.Component, r.Trait = "web", o.GetLabels()[oam.TraitTypeLabel]
		if o == workload {
			r.Trait = ""
		}
		if o.GetKind() == "Deployment" {
			require.NoError(b, unstructured.SetNestedField(o.Object, int64(1), "spec", "replicas"))
			require.NoError(b, unstructured.SetNestedMap(o.Object, map[string]interface{}{
				"observedGeneration": int64(1), "readyReplicas": int64(1), "replicas": int64(1), "updatedReplicas": int64(1), "availableReplicas": int64(1)}, "status"))
			o.SetGeneration(1)
		}
		keeper.recorded = append(keeper.recorded, r)
		require.NoError(b, cli.Create(ctx, o))
	}
	h.resourceKeeper = keeper
	_, ok := h.appliedComponent(ctx, parser, af, comp, nil, "", "ns")
	require.True(b, ok, "the benchmark's component is rendered")

	for name, check := range map[string]oamprovidertypes.ComponentHealthCheck{
		"rendered": h.checkComponentHealth(parser, af), "recorded": h.checkAppliedComponentHealth(parser, af),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				healthy, _, _, _, err := check(ctx, comp, nil, "", "ns")
				require.NoError(b, err)
				require.True(b, healthy)
			}
		})
	}
}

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
	"path/filepath"
	sysruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	testdef "github.com/kubevela/pkg/util/test/definition"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("Live workload handed to traits as context.output", func() {
	const ns, name = "team-b", "shop"

	// ownedBy is the labels an apply of this Application's component sets.
	ownedBy := func(app string) map[string]string {
		return map[string]string{oam.LabelAppName: app, oam.LabelAppNamespace: ns, oam.LabelAppComponent: name}
	}

	Context("which recorded object is read", func() {
		var (
			ctx   context.Context
			cli   client.Client
			app   *v1beta1.Application
			reads []liveRead
			// refused is why the last read handed nothing over, if it did not.
			refused string
		)

		BeforeEach(func() { authenticateApplications(GinkgoT()) })

		build := func(live *corev1.ConfigMap, policies ...v1beta1.AppPolicy) {
			ctx = context.Background()
			reads = nil
			b := fake.NewClientBuilder().WithScheme(common2.Scheme).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*v1beta1.ResourceTracker); !ok {
						r := liveRead{cluster: multicluster.ClusterNameInContext(ctx), namespace: key.Namespace, name: key.Name}
						if u, ok := request.UserFrom(ctx); ok && u != nil {
							r.user = u.GetName()
						}
						reads = append(reads, r)
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			if live != nil {
				b = b.WithObjects(live)
			}
			cli = b.Build()
			app = &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: ns, UID: "shop-uid", Generation: 1,
				Annotations: map[string]string{oam.AnnotationApplicationUsername: "bob"},
			}, Spec: v1beta1.ApplicationSpec{Policies: policies}}
		}

		var recordAs func(metaOnly bool) *v1beta1.ResourceTracker

		// record makes the tracker of the Application's current generation and
		// records the component's workload in it, as a dispatch does.
		record := func() *v1beta1.ResourceTracker { return recordAs(false) }

		// recordMetaOnly records the workload as apply-once does: no manifest.
		recordMetaOnly := func() *v1beta1.ResourceTracker { return recordAs(true) }

		recordAs = func(metaOnly bool) *v1beta1.ResourceTracker {
			rt, err := resourcetracker.CreateTracker(ctx, cli, appkeeper.NewAppResourceTracker(app), v1beta1.ResourceTrackerTypeVersioned)
			Expect(err).Should(Succeed())
			manifest := &unstructured.Unstructured{}
			manifest.SetAPIVersion("v1")
			manifest.SetKind("ConfigMap")
			manifest.SetNamespace(ns)
			manifest.SetName(name)
			manifest.SetLabels(ownedBy(name))
			rt.AddManagedResource(manifest, metaOnly, false, "")
			Expect(cli.Update(ctx, rt)).Should(Succeed())
			return rt
		}

		// edit moves the Application to its next generation, whose tracker does
		// not exist until the new revision first dispatches.
		edit := func() { app.Generation++ }

		read := func() map[string]interface{} {
			keeper, err := appkeeper.New(ctx, cli, app)
			Expect(err).Should(Succeed())
			h := &AppHandler{Client: cli, app: app, resourceKeeper: keeper}
			workload := &unstructured.Unstructured{}
			workload.SetAPIVersion("v1")
			workload.SetKind("ConfigMap")
			// liveWorkloadOutput labels the rendered workload with its type.
			workload.SetLabels(map[string]string{oam.WorkloadTypeLabel: "live-output-deployment"})
			ctxData := &velaprocess.ContextData{AppName: name, CompName: name, Namespace: ns, Cluster: "local"}
			reads = nil
			out, why, err := h.readTrackedWorkload(ctx, appfile.NewBasicContext(*ctxData, nil), workload, ctxData)
			Expect(err).Should(Succeed())
			refused = why
			return out
		}

		It("reads, on the first render after an edit, the object the previous revision recorded", func() {
			build(configMap(ns, name, ownedBy(name)))
			record()
			edit()
			Expect(read()).ShouldNot(BeNil())
			Expect(reads).Should(Equal([]liveRead{{user: "bob", cluster: "local", namespace: ns, name: name}}))
		})

		It("does not read an object of the same name that no revision recorded", func() {
			build(configMap(ns, name, ownedBy(name)))
			edit()
			Expect(read()).Should(BeNil())
			Expect(refused).Should(Equal(liveOutputNotRecorded))
			Expect(reads).Should(BeEmpty())
		})

		It("does not read an object only a history tracker being deleted records", func() {
			build(configMap(ns, name, ownedBy(name)))
			rt := record()
			Expect(cli.Delete(ctx, rt)).Should(Succeed())
			edit()
			Expect(read()).Should(BeNil())
			Expect(reads).Should(BeEmpty())
		})

		// Without the pre-dispatch dry run a manifest is recorded before its apply,
		// so an apply the ownership check refuses still leaves it recorded.
		It("does not hand over a recorded object the Application does not manage", func() {
			build(configMap(ns, name, nil))
			record()
			Expect(read()).Should(BeNil())
			Expect(refused).Should(Equal(liveOutputNotOwned))
		})

		It("does not hand over a recorded object another Application manages", func() {
			build(configMap(ns, name, ownedBy("other")))
			record()
			Expect(read()).Should(BeNil())
		})

		It("hands over an object a read-only policy reads, which the Application never labels", func() {
			build(configMap(ns, name, nil), v1beta1.AppPolicy{
				Name: "ro", Type: v1alpha1.ReadOnlyPolicyType,
				Properties: &runtime.RawExtension{Raw: []byte(`{"rules":[{"selector":{"resourceTypes":["ConfigMap"]}}]}`)},
			})
			record()
			Expect(read()).ShouldNot(BeNil())
		})

		// Apply-once records no manifest, so the rule is matched against the
		// rendered workload, as dispatch matched it, not the bare record.
		It("hands over an object a read-only policy selects by component type, when the tracker stores no manifest", func() {
			build(configMap(ns, name, nil), v1beta1.AppPolicy{
				Name: "ro", Type: v1alpha1.ReadOnlyPolicyType,
				Properties: &runtime.RawExtension{Raw: []byte(`{"rules":[{"selector":{"componentTypes":["live-output-deployment"]}}]}`)},
			})
			recordMetaOnly()
			Expect(read()).ShouldNot(BeNil())
		})
	})

	Context("through the reconciler", func() {
		ctx := context.Background()

		BeforeEach(func() {
			authenticateApplications(GinkgoT())
			featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.MultiStageComponentApply, true)
			_, file, _, _ := sysruntime.Caller(0)
			for _, def := range []string{"live-output-deployment", "live-output-copy", "live-output-copy-post", "live-output-broken-post"} {
				Expect(testdef.InstallDefinitionFromYAML(ctx, k8sClient, filepath.Join(file, "../testdata/definitions/", def+".yaml"), nil)).
					Should(SatisfyAny(Succeed(), &util.AlreadyExistMatcher{}))
			}
		})

		newApp := func(namespace, image, trait string) *v1beta1.Application {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).Should(Succeed())
			return &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: namespace,
					Annotations: map[string]string{oam.AnnotationApplicationUsername: "bob"}},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
					Name: name, Type: "live-output-deployment",
					Properties: &runtime.RawExtension{Raw: []byte(`{"image":"` + image + `"}`)},
					Traits:     []common.ApplicationTrait{{Type: trait}},
				}}},
			}
		}

		reconcileUntilRunning := func(r *Reconciler, app *v1beta1.Application) {
			key := client.ObjectKeyFromObject(app)
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
				g.Expect(err).ShouldNot(HaveOccurred())
				cur := &v1beta1.Application{}
				g.Expect(k8sClient.Get(ctx, key, cur)).Should(Succeed())
				g.Expect(cur.Status.ObservedGeneration).Should(Equal(cur.Generation))
				g.Expect(cur.Status.Phase).Should(Equal(common.ApplicationRunning))
			}, 20*time.Second, 300*time.Millisecond).Should(Succeed())
		}

		// setLiveStatus gives the live workload a status, as its controller would.
		// Traits see only the status of the live object, and envtest runs no
		// Deployment controller.
		setLiveStatus := func(namespace string, replicas int32) {
			d := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, d)).Should(Succeed())
			d.Status.Replicas = replicas
			Expect(k8sClient.Status().Update(ctx, d)).Should(Succeed())
		}

		It("keeps context.output on the first render after an edit, for a workload healthy in one pass", func() {
			app := newApp("live-output-edit", "busybox:1", "live-output-copy")
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			reconcileUntilRunning(reconciler, app)
			setLiveStatus(app.Namespace, 3)

			By("editing the component, which starts a new revision")
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).Should(Succeed())
			app.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"busybox:2"}`)}
			Expect(k8sClient.Update(ctx, app)).Should(Succeed())
			reconcileUntilRunning(reconciler, app)

			copied := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: name + "-copy"}, copied)).Should(Succeed())
			Expect(copied.Data["replicas"]).Should(Equal("3"),
				"the trait rendered for the new revision saw no live workload")
		})

		It("reads for a PostDispatch trait as the Application's requester", func() {
			namespace := "live-output-post"
			var mu sync.Mutex
			var asController []string
			watcher, err := client.NewWithWatch(cfg, client.Options{Scheme: testScheme})
			Expect(err).Should(Succeed())
			// Only the component's own objects: the controller reads its trackers,
			// revisions and definitions as itself.
			cli := interceptor.NewClient(watcher, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if key.Namespace == namespace && strings.HasPrefix(key.Name, name) {
						if u, ok := request.UserFrom(ctx); !ok || u == nil || u.GetName() == "" {
							mu.Lock()
							asController = append(asController, key.Name)
							mu.Unlock()
						}
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			r := &Reconciler{Client: cli, Scheme: testScheme, Recorder: event.NewAPIRecorder(recorder), appRevisionLimit: appRevisionLimit}

			app := newApp(namespace, "busybox:1", "live-output-copy-post")
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			reconcileUntilRunning(r, app)
			setLiveStatus(namespace, 3)

			By("the PostDispatch trait was applied with the live workload")
			post := &corev1.ConfigMap{}
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name + "-post"}, post)).Should(Succeed())
				g.Expect(post.Data["replicas"]).Should(Equal("3"))
			}, 20*time.Second, 300*time.Millisecond).Should(Succeed())

			mu.Lock()
			defer mu.Unlock()
			Expect(asController).Should(BeEmpty(), "the component's objects were read as the controller, not the requester")
		})

		It("applies a component's PostDispatch traits when another component's fail", func() {
			namespace := "live-output-post-others"
			app := newApp(namespace, "busybox:1", "live-output-broken-post")
			app.Spec.Components[0].Name = "broken"
			app.Spec.Components = append(app.Spec.Components, common.ApplicationComponent{
				Name: name, Type: "live-output-deployment",
				Properties: &runtime.RawExtension{Raw: []byte(`{"image":"busybox:1"}`)},
				Traits:     []common.ApplicationTrait{{Type: "live-output-copy-post"}},
			})
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			key := client.ObjectKeyFromObject(app)

			By("the component after the failing one still gets its PostDispatch trait")
			var reconcileErr error
			Eventually(func(g Gomega) {
				_, reconcileErr = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
				g.Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name + "-post"}, &corev1.ConfigMap{})).Should(Succeed())
			}, 20*time.Second, 300*time.Millisecond).Should(Succeed())

			By("the failing component is still reported")
			Expect(reconcileErr).Should(HaveOccurred())
			Expect(reconcileErr.Error()).Should(ContainSubstring("PostDispatch traits of component broken"))
		})
	})
})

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

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	apputil "github.com/oam-dev/kubevela/pkg/utils/app"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("RollbackApplicationWithRevision", func() {
	const ns = "default"
	ctx := context.Background()

	spec := func(image string) v1beta1.ApplicationSpec {
		return v1beta1.ApplicationSpec{Components: []apicommon.ApplicationComponent{{Name: "web", Type: "webservice"}}, Policies: []v1beta1.AppPolicy{{Name: image, Type: "topology"}}}
	}
	revision := func(num int, s v1beta1.ApplicationSpec) *v1beta1.ApplicationRevision {
		rev := &v1beta1.ApplicationRevision{TypeMeta: metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ApplicationRevisionKind}, ObjectMeta: metav1.ObjectMeta{
			Name: "myapp-v" + strconv.Itoa(num), Namespace: ns,
			Labels: map[string]string{oam.LabelAppName: "myapp", oam.LabelAppRevisionHash: "hash" + strconv.Itoa(num)},
		}}
		rev.Spec.Application.Spec = s
		return rev
	}
	// The app was edited back to the spec of v1, so its latest revision is v1
	// while v2 and v3 still exist.
	appAtV1 := func() *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "myapp", Namespace: ns}, Spec: spec("a")}
		a.Status.LatestRevision = &apicommon.Revision{Name: "myapp-v1", Revision: 1}
		return a
	}
	objects := func() []client.Object {
		return []client.Object{appAtV1(), revision(1, spec("a")), revision(2, spec("b")), revision(3, spec("c"))}
	}

	It("names the new revision after the highest existing one", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).Build()
		rev, app, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).NotTo(HaveOccurred())
		Expect(rev.Name).To(Equal("myapp-v4"))
		Expect(app.Status.LatestRevision.Name).To(Equal("myapp-v4"))

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Spec).To(Equal(spec("b")))
		Expect(oam.GetPublishVersion(got)).To(Equal("rollback-1"))

		v3 := &v1beta1.ApplicationRevision{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp-v3"}, v3)).To(Succeed())
		Expect(v3.Spec.Application.Spec).To(Equal(spec("c")), "an existing revision is never overwritten")
	})

	It("refuses a revision whose compressed spec could not be decoded instead of rolling back to an empty spec", func() {
		// Read as is, such a revision has no components; rolling back to it would empty the
		// Application and delete everything it runs.
		bad := &v1beta1.ApplicationRevision{}
		Expect(json.Unmarshal([]byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"ApplicationRevision","metadata":{"name":"myapp-v2","namespace":"default","labels":{"app.oam.dev/name":"myapp"}},"spec":{"compression":{"type":"gzip","data":"eHh4"}}}`), bad)).To(Succeed())
		Expect(bad.Spec.DecodeError()).To(HaveOccurred())
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(appAtV1(), revision(1, spec("a")), bad).WithStatusSubresource(&v1beta1.Application{}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("compressed spec of this ApplicationRevision cannot be used")))

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Spec).To(Equal(spec("a")), "the Application is left as it was")
		rev := &v1beta1.ApplicationRevision{}
		Expect(apierrors.IsNotFound(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp-v3"}, rev))).To(BeTrue(), "no revision is created")
	})

	It("makes the new revision the Application's, so a pinned Application renders from it", func() {
		app := appAtV1()
		app.UID = "uid-myapp"
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).
			WithObjects(app, revision(1, spec("a")), revision(2, spec("b")), revision(3, spec("c"))).
			WithStatusSubresource(&v1beta1.Application{}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).NotTo(HaveOccurred())

		v4 := &v1beta1.ApplicationRevision{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp-v4"}, v4)).To(Succeed())
		owner := metav1.GetControllerOf(v4)
		Expect(owner).NotTo(BeNil(), "controlled by the Application")
		Expect(owner.UID).To(BeEquivalentTo("uid-myapp"))
		Expect(owner.Kind).To(Equal(v1beta1.ApplicationKind))
		Expect(v4.Labels[oam.LabelAppName]).To(Equal("myapp"))
	})

	It("removes the new revision and keeps the rollback spec when its status cannot be updated", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
				return errors.New("status boom")
			}}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("status boom")))

		rev := &v1beta1.ApplicationRevision{}
		Expect(apierrors.IsNotFound(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp-v4"}, rev))).To(BeTrue(), "the new revision is removed")
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		// Putting the spec back would bump the generation again, which deletes the
		// app's resources on controllers without the fix for #7816.
		Expect(got.Spec).To(Equal(spec("b")), "the rollback spec stays")
		Expect(oam.GetPublishVersion(got)).To(Equal("rollback-1"))
		Expect(oam.GetControllerRequirement(got)).To(BeEmpty(), "the app is unfrozen")
		Expect(got.Status.LatestRevision.Name).To(Equal("myapp-v1"), "the status still points at the revision that exists")
	})

	It("removes the new revision when the app cannot be frozen", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, ok := obj.(*v1beta1.Application); ok {
					return errors.New("update boom")
				}
				return c.Update(ctx, obj, opts...)
			}}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("update boom")))

		rev := &v1beta1.ApplicationRevision{}
		Expect(apierrors.IsNotFound(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp-v4"}, rev))).To(BeTrue(), "the new revision is removed")
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Spec).To(Equal(spec("a")))
	})

	It("restores the status when the update reports an error after it applied", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				a, ok := obj.(*v1beta1.Application)
				if ok && a.Status.LatestRevision != nil && a.Status.LatestRevision.Name == "myapp-v4" {
					Expect(c.SubResource(sub).Update(ctx, obj)).To(Succeed())
					return errors.New("timed out after it applied")
				}
				return c.SubResource(sub).Update(ctx, obj)
			}}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("timed out after it applied")))
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Status.LatestRevision.Name).To(Equal("myapp-v1"), "not left pointing at the deleted revision")
	})

	It("keeps a newer status written by someone else while it recovers", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				a, ok := obj.(*v1beta1.Application)
				if ok && a.Status.LatestRevision != nil && a.Status.LatestRevision.Name == "myapp-v4" {
					// The controller moved the app on meanwhile.
					a.Status.LatestRevision = &apicommon.Revision{Name: "myapp-v9", Revision: 9}
					Expect(c.SubResource(sub).Update(ctx, a)).To(Succeed())
					return errors.New("conflict after it applied")
				}
				return c.SubResource(sub).Update(ctx, obj)
			}}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(HaveOccurred())
		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Status.LatestRevision.Name).To(Equal("myapp-v9"), "the newer status is kept")
	})

	It("never touches the app when the new revision cannot be created", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return errors.New("boom")
			}}).Build()
		before := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, before)).To(Succeed())
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("boom")))

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.ResourceVersion).To(Equal(before.ResourceVersion), "the app is not written at all")
		Expect(got.Spec).To(Equal(spec("a")))
		Expect(got.Annotations).NotTo(HaveKey(oam.AnnotationPublishVersion), "no publishVersion is left behind")
		Expect(oam.GetControllerRequirement(got)).To(BeEmpty(), "the app is unfrozen")
	})
})

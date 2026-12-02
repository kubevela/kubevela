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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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
			Name: "myapp-v" + string(rune('0'+num)), Namespace: ns,
			Labels: map[string]string{oam.LabelAppName: "myapp", oam.LabelAppRevisionHash: "hash" + string(rune('0'+num))},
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

	It("leaves the app as it was when the new revision cannot be created", func() {
		cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objects()...).WithStatusSubresource(&v1beta1.Application{}).
			WithInterceptorFuncs(interceptor.Funcs{Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return errors.New("boom")
			}}).Build()
		_, _, err := apputil.RollbackApplicationWithRevision(ctx, cli, "myapp", ns, "myapp-v2", "rollback-1")
		Expect(err).To(MatchError(ContainSubstring("boom")))

		got := &v1beta1.Application{}
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: "myapp"}, got)).To(Succeed())
		Expect(got.Spec).To(Equal(spec("a")), "the spec is restored")
		Expect(got.Annotations).NotTo(HaveKey(oam.AnnotationPublishVersion), "no publishVersion is left behind")
		Expect(oam.GetControllerRequirement(got)).To(BeEmpty(), "the app is unfrozen")
	})
})

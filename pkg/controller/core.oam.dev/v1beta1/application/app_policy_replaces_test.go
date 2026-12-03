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

	monitorContext "github.com/kubevela/pkg/monitor/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

var _ = Describe("Application-scoped policies named by a replaced type", func() {
	namespace := "policy-replaces-test"
	var ctx context.Context

	BeforeEach(func() {
		ctx = util.SetNamespaceInCtx(context.Background(), namespace)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).
			Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))
		Expect(utilfeature.DefaultMutableFeatureGate.Set("EnableApplicationScopedPolicies=true")).ToNot(HaveOccurred())
		policyScopeIndex.client = k8sClient
		policyScopeIndex.initialized = false
	})

	It("renders the replacing definition once the old one is gone", func() {
		labels, replaces, err := naming.ReplacesStamp([]string{"team-labels"})
		Expect(err).ShouldNot(HaveOccurred())
		replacing := &v1beta1.PolicyDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "team-labels-v2", Namespace: namespace, Labels: labels,
				Annotations: map[string]string{velatypes.AnnoDefinitionReplaces: replaces}},
			Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: team: string
output: labels: team: parameter.team
`}}},
		}
		createPolicyDefAndIndex(ctx, replacing)
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, replacing)).Should(Succeed())
			policyScopeIndex.Delete(replacing.Name, namespace)
		})
		app := &v1beta1.Application{
			TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ApplicationKind},
			ObjectMeta: metav1.ObjectMeta{Name: "replaced-policy-app", Namespace: namespace},
			Spec: v1beta1.ApplicationSpec{
				Components: []common.ApplicationComponent{{Name: "c", Type: "webservice"}},
				Policies: []v1beta1.AppPolicy{{Name: "labels", Type: "team-labels",
					Properties: &runtime.RawExtension{Raw: []byte(`{"team":"platform"}`)}}},
			},
		}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, app)).Should(Succeed()) })

		handler := &AppHandler{Client: k8sClient}
		_, err = handler.ApplyApplicationScopeTransforms(monitorContext.NewTraceContext(ctx, "test"), app)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(app.Labels).Should(HaveKeyWithValue("team", "platform"))
	})
})

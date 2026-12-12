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

package resourcekeeper

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// managed is a ConfigMap record for component.
func managed(component, name string, deleted bool) v1beta1.ManagedResource {
	return v1beta1.ManagedResource{
		ClusterObjectReference: apicommon.ClusterObjectReference{
			ObjectReference: corev1.ObjectReference{APIVersion: "v1", Kind: "ConfigMap", Name: name, Namespace: "ns"},
		},
		OAMObjectReference: apicommon.OAMObjectReference{Component: component},
		Deleted:            deleted,
	}
}

// keeperPolicies are the policies a test keeper is given.
type keeperPolicies struct {
	SharedResource *v1alpha1.SharedResourcePolicySpec
	TakeOver       *v1alpha1.TakeOverPolicySpec
	ReadOnly       *v1alpha1.ReadOnlyPolicySpec
}

var _ = Describe("Resources recorded for a component", func() {
	names := func(mrs []v1beta1.ManagedResource) []string {
		var out []string
		for _, mr := range mrs {
			out = append(out, mr.Name)
		}
		return out
	}
	tracker := func(mrs ...v1beta1.ManagedResource) *v1beta1.ResourceTracker {
		return &v1beta1.ResourceTracker{Spec: v1beta1.ResourceTrackerSpec{ManagedResources: mrs}}
	}

	It("include what earlier revisions recorded, unless their tracker is being deleted", func() {
		deleting := tracker(managed("db", "db-collected", false))
		now := metav1.Now()
		deleting.SetDeletionTimestamp(&now)
		h := &resourceKeeper{
			_currentRT:  tracker(),
			_rootRT:     tracker(managed("db", "db-shared", false)),
			_historyRTs: []*v1beta1.ResourceTracker{tracker(managed("db", "db-workload", false), managed("db", "db-gone", true), managed("api", "api", false)), deleting, nil},
		}
		Expect(names(h.RecordedComponentResources("db"))).Should(ConsistOf("db-shared", "db-workload"))
	})
})

var _ = Describe("Whether the keeper applies over a live object", func() {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns"}}
	mr := managed("db", "db", false)

	live := func(labels, annotations map[string]string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind("ConfigMap")
		u.SetNamespace("ns")
		u.SetName("db")
		u.SetResourceVersion("1")
		u.SetLabels(labels)
		u.SetAnnotations(annotations)
		return u
	}
	ownedBy := func(name string) map[string]string {
		return map[string]string{oam.LabelAppName: name, oam.LabelAppNamespace: "ns"}
	}
	allConfigMaps := v1alpha1.ResourcePolicyRuleSelector{ResourceTypes: []string{"ConfigMap"}}
	keeper := func(p keeperPolicies) *resourceKeeper {
		return &resourceKeeper{app: app, sharedResourcePolicy: p.SharedResource, takeOverPolicy: p.TakeOver, readOnlyPolicy: p.ReadOnly}
	}

	It("accepts an object the owner controls", func() {
		Expect(keeper(keeperPolicies{}).AppliesOver(mr, nil, live(ownedBy("app"), nil))).Should(BeTrue())
	})

	It("refuses an object nobody manages, and one another owner manages", func() {
		Expect(keeper(keeperPolicies{}).AppliesOver(mr, nil, live(nil, nil))).Should(BeFalse())
		Expect(keeper(keeperPolicies{}).AppliesOver(mr, nil, live(ownedBy("other"), nil))).Should(BeFalse())
	})

	It("accepts, as dispatch does, what a read-only or take-over policy lets it at", func() {
		Expect(keeper(keeperPolicies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: allConfigMaps}}}}).AppliesOver(mr, nil, live(nil, nil))).Should(BeTrue())
		Expect(keeper(keeperPolicies{TakeOver: &v1alpha1.TakeOverPolicySpec{Rules: []v1alpha1.TakeOverPolicyRule{{Selector: allConfigMaps}}}}).AppliesOver(mr, nil, live(nil, nil))).Should(BeTrue())
	})

	It("matches a policy against what the record says of the manifest, not against the live object's labels", func() {
		webservices := v1alpha1.ResourcePolicyRuleSelector{CompTypes: []string{"webservice"}}
		foreign := map[string]string{oam.WorkloadTypeLabel: "webservice", oam.LabelAppComponent: "other"}
		readOnly := func(selector v1alpha1.ResourcePolicyRuleSelector) keeperPolicies {
			return keeperPolicies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: selector}}}}
		}
		takeOver := func(selector v1alpha1.ResourcePolicyRuleSelector) keeperPolicies {
			return keeperPolicies{TakeOver: &v1alpha1.TakeOverPolicySpec{Rules: []v1alpha1.TakeOverPolicyRule{{Selector: selector}}}}
		}
		By("a rule the live object's own labels would match does not let it through")
		Expect(keeper(readOnly(webservices)).AppliesOver(mr, nil, live(foreign, nil))).Should(BeFalse())
		Expect(keeper(takeOver(webservices)).AppliesOver(mr, nil, live(foreign, nil))).Should(BeFalse())
		otherComponent := v1alpha1.ResourcePolicyRuleSelector{CompNames: []string{"other"}}
		Expect(keeper(readOnly(otherComponent)).AppliesOver(mr, nil, live(foreign, nil))).Should(BeFalse())
		By("a rule on the recorded component does")
		recorded := v1alpha1.ResourcePolicyRuleSelector{CompNames: []string{"db"}}
		Expect(keeper(readOnly(recorded)).AppliesOver(mr, nil, live(foreign, nil))).Should(BeTrue())
	})

	It("matches a policy against the rendered manifest when the current record stores none, not an earlier revision's", func() {
		manifest := func(compType string) *unstructured.Unstructured {
			u := live(map[string]string{oam.WorkloadTypeLabel: compType, oam.LabelAppComponent: "db"}, nil)
			u.SetResourceVersion("")
			return u
		}
		earlier := managed("db", "db", false)
		earlier.Data = &runtime.RawExtension{Object: manifest("worker")}
		h := keeper(keeperPolicies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: v1alpha1.ResourcePolicyRuleSelector{CompTypes: []string{"webservice"}}}}}})
		h._currentRT = &v1beta1.ResourceTracker{Spec: v1beta1.ResourceTrackerSpec{ManagedResources: []v1beta1.ManagedResource{mr}}}
		h._historyRTs = []*v1beta1.ResourceTracker{{Spec: v1beta1.ResourceTrackerSpec{ManagedResources: []v1beta1.ManagedResource{earlier}}}}
		Expect(h.AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeTrue())
	})

	It("accepts another owner's object only when it is shared and the policy shares it", func() {
		shared := keeperPolicies{SharedResource: &v1alpha1.SharedResourcePolicySpec{Rules: []v1alpha1.SharedResourcePolicyRule{{Selector: allConfigMaps}}}}
		sharedBy := map[string]string{oam.AnnotationAppSharedBy: "ns/other"}
		Expect(keeper(shared).AppliesOver(mr, nil, live(ownedBy("other"), sharedBy))).Should(BeTrue())
		Expect(keeper(shared).AppliesOver(mr, nil, live(ownedBy("other"), nil))).Should(BeFalse())
		Expect(keeper(keeperPolicies{}).AppliesOver(mr, nil, live(ownedBy("other"), sharedBy))).Should(BeFalse())
	})
})

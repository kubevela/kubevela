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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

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
		By("ComponentResources, which other callers use, still reads only the current and root trackers")
		Expect(names(h.ComponentResources("db"))).Should(ConsistOf("db-shared"))
	})

	It("give the labels each manifest was applied with, or none where there is no manifest to read", func() {
		with := func(name string, data *runtime.RawExtension) v1beta1.ManagedResource {
			mr := managed("db", name, false)
			mr.Data = data
			return mr
		}
		object := &unstructured.Unstructured{Object: map[string]interface{}{}}
		object.SetLabels(map[string]string{"from": "object"})
		h := &resourceKeeper{
			_currentRT: tracker(
				with("just-recorded", &runtime.RawExtension{Object: object}),
				with("read-back", &runtime.RawExtension{Raw: []byte(`{"metadata":{"labels":{"from":"json"}}}`)}),
				with("unlabelled", &runtime.RawExtension{Raw: []byte(`{"metadata":{}}`)}),
				with("reference-only", nil),
				with("empty", &runtime.RawExtension{}),
				with("broken", &runtime.RawExtension{Raw: []byte(`{"metadata":`)}),
				managed("db", "deleted", true), managed("api", "other", false)),
			_rootRT:     tracker(with("in-root", &runtime.RawExtension{Raw: []byte(`{"metadata":{"labels":{"from":"root"}}}`)})),
			_historyRTs: []*v1beta1.ResourceTracker{tracker(managed("db", "earlier", false))},
		}
		current, root := h._currentRT.DeepCopy(), h._rootRT.DeepCopy()
		got := map[string]string{}
		for _, r := range h.ComponentManifestLabels("db") {
			Expect(r.Data).Should(BeNil())
			got[r.Name] = r.Labels["from"]
		}
		Expect(got).Should(Equal(map[string]string{"just-recorded": "object", "read-back": "json", "unlabelled": "",
			"reference-only": "", "empty": "", "broken": "", "in-root": "root"}))
		Expect(h._currentRT).Should(Equal(current))
		Expect(h._rootRT).Should(Equal(root))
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
	keeper := func(p Policies) *resourceKeeper { return &resourceKeeper{owner: newAppOwner(app), policies: p} }

	It("accepts an object the owner controls", func() {
		Expect(keeper(Policies{}).AppliesOver(mr, nil, live(ownedBy("app"), nil))).Should(BeTrue())
	})

	It("refuses an object nobody manages, and one another owner manages", func() {
		Expect(keeper(Policies{}).AppliesOver(mr, nil, live(nil, nil))).Should(BeFalse())
		Expect(keeper(Policies{}).AppliesOver(mr, nil, live(ownedBy("other"), nil))).Should(BeFalse())
	})

	It("accepts, as dispatch does, what a read-only or take-over policy lets it at", func() {
		Expect(keeper(Policies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: allConfigMaps}}}}).AppliesOver(mr, nil, live(nil, nil))).Should(BeTrue())
		Expect(keeper(Policies{TakeOver: &v1alpha1.TakeOverPolicySpec{Rules: []v1alpha1.TakeOverPolicyRule{{Selector: allConfigMaps}}}}).AppliesOver(mr, nil, live(nil, nil))).Should(BeTrue())
	})

	It("matches a policy against what the record says of the manifest, not against the live object's labels", func() {
		webservices := v1alpha1.ResourcePolicyRuleSelector{CompTypes: []string{"webservice"}}
		foreign := map[string]string{oam.WorkloadTypeLabel: "webservice", oam.LabelAppComponent: "other"}
		readOnly := func(selector v1alpha1.ResourcePolicyRuleSelector) Policies {
			return Policies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: selector}}}}
		}
		takeOver := func(selector v1alpha1.ResourcePolicyRuleSelector) Policies {
			return Policies{TakeOver: &v1alpha1.TakeOverPolicySpec{Rules: []v1alpha1.TakeOverPolicyRule{{Selector: selector}}}}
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

	It("matches a policy against the rendered manifest when the current record stores none or there is none, not an earlier revision's", func() {
		manifest := func(compType string) *unstructured.Unstructured {
			u := live(map[string]string{oam.WorkloadTypeLabel: compType, oam.LabelAppComponent: "db"}, nil)
			u.SetResourceVersion("")
			return u
		}
		earlier := managed("db", "db", false)
		earlier.Data = &runtime.RawExtension{Object: manifest("worker")}
		withHistory := func(compType string) *resourceKeeper {
			h := keeper(Policies{ReadOnly: &v1alpha1.ReadOnlyPolicySpec{Rules: []v1alpha1.ReadOnlyPolicyRule{{Selector: v1alpha1.ResourcePolicyRuleSelector{CompTypes: []string{compType}}}}}})
			h._currentRT = &v1beta1.ResourceTracker{Spec: v1beta1.ResourceTrackerSpec{ManagedResources: []v1beta1.ManagedResource{mr}}}
			h._historyRTs = []*v1beta1.ResourceTracker{{Spec: v1beta1.ResourceTrackerSpec{ManagedResources: []v1beta1.ManagedResource{earlier}}}}
			return h
		}
		Expect(withHistory("webservice").AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeTrue())
		By("a rule only the earlier revision's manifest matches does not let it through")
		Expect(withHistory("worker").AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeFalse())
		By("nor when the current record holds an empty manifest")
		emptyRecord := withHistory("worker")
		emptyRecord._currentRT.Spec.ManagedResources[0].Data = &runtime.RawExtension{}
		Expect(emptyRecord.AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeFalse())
		By("nor when the current tracker does not record it at all")
		notRecorded := withHistory("worker")
		notRecorded._currentRT.Spec.ManagedResources = nil
		Expect(notRecorded.AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeFalse())
		By("nor when the tracker recording it is being deleted")
		now := metav1.Now()
		notRecorded._historyRTs[0].SetDeletionTimestamp(&now)
		Expect(notRecorded.AppliesOver(mr, manifest("webservice"), live(nil, nil))).Should(BeFalse())
	})

	It("accepts another owner's object only when it is shared and the policy shares it", func() {
		shared := Policies{SharedResource: &v1alpha1.SharedResourcePolicySpec{Rules: []v1alpha1.SharedResourcePolicyRule{{Selector: allConfigMaps}}}}
		sharedBy := map[string]string{oam.AnnotationAppSharedBy: "ns/other"}
		Expect(keeper(shared).AppliesOver(mr, nil, live(ownedBy("other"), sharedBy))).Should(BeTrue())
		Expect(keeper(shared).AppliesOver(mr, nil, live(ownedBy("other"), nil))).Should(BeFalse())
		Expect(keeper(Policies{}).AppliesOver(mr, nil, live(ownedBy("other"), sharedBy))).Should(BeFalse())
	})
})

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

package health

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

// bucket is a custom resource kstatus has no rules for, with whatever status
// the case gives it.
func bucket(name string, status map[string]interface{}) map[string]interface{} {
	obj := map[string]interface{}{
		"apiVersion": "s3.aws.example.com/v1",
		"kind":       "Bucket",
		"metadata":   map[string]interface{}{"name": name, "generation": int64(1)},
	}
	if status != nil {
		obj["status"] = status
	}
	return obj
}

func readyCond(status, message string) map[string]interface{} {
	return map[string]interface{}{"conditions": []interface{}{
		map[string]interface{}{"type": "Ready", "status": status, "message": message},
	}}
}

func configMap(name string) map[string]interface{} {
	return map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]interface{}{"name": name},
	}
}

func objectsContext(output map[string]interface{}, outputs map[string]interface{}) map[string]interface{} {
	ctx := map[string]interface{}{}
	if output != nil {
		ctx["output"] = output
	}
	if outputs != nil {
		ctx["outputs"] = outputs
	}
	return ctx
}

func statusOf(ctx map[string]interface{}, req *StatusRequest) *StatusResult {
	res, err := GetStatus(ctx, req)
	Expect(err).NotTo(HaveOccurred())
	return res
}

var _ = Describe("kstatus in a health policy", func() {
	unready := func() map[string]interface{} {
		return objectsContext(bucket("photos", readyCond("False", "waiting for the bucket")), nil)
	}

	Context("switching it on", func() {
		It("leaves a policy without the block as it is", func() {
			res := statusOf(unready(), &StatusRequest{Health: `isHealth: true`})
			Expect(res.Healthy).To(BeTrue())
		})

		It("leaves a policy whose block is not enabled as it is", func() {
			res := statusOf(unready(), &StatusRequest{Health: "isHealth: true\nkstatus: enabled: false"})
			Expect(res.Healthy).To(BeTrue())
		})

		It("is not switched on by strict alone", func() {
			res := statusOf(unready(), &StatusRequest{Health: "isHealth: true\nkstatus: strict: true"})
			Expect(res.Healthy).To(BeTrue())
		})

		It("reports unhealthy, without compiling it, a policy nested too deeply", func() {
			deep := strings.Repeat("[", nesting.MaxDepth+1) + strings.Repeat("]", nesting.MaxDepth+1)
			res, err := GetStatus(objectsContext(bucket("photos", readyCond("True", "")), nil),
				&StatusRequest{Health: "isHealth: true\nkstatus: {enabled: true}\n_x: " + deep})
			Expect(err).To(MatchError(ContainSubstring("healthPolicy: CUE is nested deeper than 1000 levels")))
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("kstatus: CUE is nested deeper than 1000 levels"))
		})

		It("still fails a policy with no isHealth and no enabled block", func() {
			_, err := GetStatus(unready(), &StatusRequest{Health: "kstatus: enabled: false"})
			Expect(err).To(HaveOccurred())
		})

		It("decides alone when the policy has no isHealth", func() {
			res := statusOf(objectsContext(bucket("photos", readyCond("True", "")), nil),
				&StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Healthy).To(BeTrue())

			res = statusOf(unready(), &StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
		})

		It("follows a parameter, with the block's defaults filled in", func() {
			policy := "isHealth: true\nif parameter.kstatus != _|_ {\n\tkstatus: parameter.kstatus\n}"
			res := statusOf(unready(), &StatusRequest{Health: policy})
			Expect(res.Healthy).To(BeTrue())

			res = statusOf(unready(), &StatusRequest{Health: policy,
				Parameter: map[string]interface{}{"kstatus": map[string]interface{}{"enabled": true}}})
			Expect(res.Healthy).To(BeFalse())
		})
	})

	Context("combined with isHealth", func() {
		It("is unhealthy when isHealth is false and kstatus is Current", func() {
			res := statusOf(objectsContext(configMap("settings"), nil),
				&StatusRequest{Health: "isHealth: false\nkstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
		})

		It("is unhealthy when isHealth is true and kstatus is not Current", func() {
			res := statusOf(unready(), &StatusRequest{Health: "isHealth: true\nkstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
		})

		It("is healthy only when both are", func() {
			res := statusOf(objectsContext(configMap("settings"), nil),
				&StatusRequest{Health: "isHealth: true\nkstatus: enabled: true"})
			Expect(res.Healthy).To(BeTrue())
		})
	})

	Context("judging each output", func() {
		It("calls a resource being deleted unhealthy", func() {
			cm := configMap("settings")
			cm["metadata"].(map[string]interface{})["deletionTimestamp"] = "2026-12-01T00:00:00Z"
			res := statusOf(objectsContext(cm, nil), &StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("output (ConfigMap/settings): Resource scheduled for deletion"))
		})

		It("checks every outputs entry as well as the output", func() {
			res := statusOf(objectsContext(configMap("settings"), map[string]interface{}{
				"store": bucket("photos", readyCond("False", "waiting for the bucket")),
			}), &StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("store (Bucket/photos): waiting for the bucket"))
		})

		It("names the first unhealthy output, the output before outputs in name order", func() {
			res := statusOf(objectsContext(configMap("settings"), map[string]interface{}{
				"zeta":  bucket("z", readyCond("False", "zeta waits")),
				"alpha": bucket("a", readyCond("False", "alpha waits")),
			}), &StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Message).To(Equal("alpha (Bucket/a): alpha waits"))
		})

		It("names an output with no kind or name by the output alone", func() {
			res := statusOf(objectsContext(map[string]interface{}{"apiVersion": "v1", "metadata": map[string]interface{}{"deletionTimestamp": "2026-12-01T00:00:00Z"}}, nil),
				&StatusRequest{Health: "kstatus: enabled: true"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(HavePrefix("output: "))
		})

		It("leaves the message to customStatus when it sets one", func() {
			res := statusOf(unready(), &StatusRequest{
				Health: "kstatus: enabled: true",
				Custom: `message: "the bucket is on its way"`,
			})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("the bucket is on its way"))
		})

		It("exposes each result to customStatus and details", func() {
			res := statusOf(objectsContext(bucket("photos", readyCond("False", "waiting")), map[string]interface{}{
				"cfg": configMap("settings"),
			}), &StatusRequest{
				Health:  "kstatus: enabled: true",
				Custom:  `message: "\(context.status.kstatus.output.status), \(context.status.kstatus.outputs.cfg.status)"`,
				Details: `bucket: context.status.kstatus.output.message`,
			})
			Expect(res.Message).To(Equal("InProgress, Current"))
			Expect(res.Details).To(HaveKeyWithValue("bucket", "waiting"))
		})
	})

	Context("strict", func() {
		It("calls a custom resource with no status yet healthy unless strict", func() {
			ctx := objectsContext(bucket("photos", nil), nil)
			Expect(statusOf(ctx, &StatusRequest{Health: "kstatus: enabled: true"}).Healthy).To(BeTrue())

			res := statusOf(ctx, &StatusRequest{Health: "kstatus: {enabled: true, strict: true}"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("output (Bucket/photos): no readiness signal yet"))
		})

		It("accepts Ready=True", func() {
			res := statusOf(objectsContext(bucket("photos", readyCond("True", "")), nil),
				&StatusRequest{Health: "kstatus: {enabled: true, strict: true}"})
			Expect(res.Healthy).To(BeTrue())
		})

		It("accepts an observed generation that has caught up", func() {
			res := statusOf(objectsContext(bucket("photos", map[string]interface{}{"observedGeneration": int64(1)}), nil),
				&StatusRequest{Health: "kstatus: {enabled: true, strict: true}"})
			Expect(res.Healthy).To(BeTrue())
		})

		It("refuses a Ready condition that is not True, strict or not, though the generation has caught up", func() {
			for _, ready := range []string{"False", "Unknown"} {
				status := readyCond(ready, "credentials rejected")
				status["observedGeneration"] = int64(1)
				for _, policy := range []string{"kstatus: enabled: true", "kstatus: {enabled: true, strict: true}"} {
					res := statusOf(objectsContext(bucket("photos", status), nil), &StatusRequest{Health: policy})
					Expect(res.Healthy).To(BeFalse(), ready+" "+policy)
					Expect(res.Message).To(Equal("output (Bucket/photos): credentials rejected"), ready+" "+policy)
				}
			}
		})

		It("waits for Established=True on a kind that carries it, strict or not", func() {
			xrd := func(established string) map[string]interface{} {
				return map[string]interface{}{
					"apiVersion": "apiextensions.crossplane.io/v1",
					"kind":       "CompositeResourceDefinition",
					"metadata":   map[string]interface{}{"name": "xbuckets.aws.example.org", "generation": int64(1)},
					"status": map[string]interface{}{"conditions": []interface{}{
						map[string]interface{}{"type": "Established", "status": established, "message": "waiting for the CRD"},
						map[string]interface{}{"type": "Offered", "status": "True"},
					}},
				}
			}
			for _, policy := range []string{"kstatus: enabled: true", "kstatus: {enabled: true, strict: true}"} {
				res := statusOf(objectsContext(xrd("False"), nil), &StatusRequest{Health: policy})
				Expect(res.Healthy).To(BeFalse(), policy)
				Expect(res.Message).To(Equal("output (CompositeResourceDefinition/xbuckets.aws.example.org): Established is False: waiting for the CRD"), policy)

				Expect(statusOf(objectsContext(xrd("True"), nil), &StatusRequest{Health: policy}).Healthy).To(BeTrue(), policy)
			}
		})

		It("leaves kinds with built-in rules to those rules", func() {
			res := statusOf(objectsContext(configMap("settings"), nil),
				&StatusRequest{Health: "kstatus: {enabled: true, strict: true}"})
			Expect(res.Healthy).To(BeTrue())
		})
	})

	Context("exclude", func() {
		ctx := func() map[string]interface{} {
			return objectsContext(configMap("settings"), map[string]interface{}{
				"store": bucket("photos", readyCond("False", "waiting")),
			})
		}

		It("skips an output by name", func() {
			res := statusOf(ctx(), &StatusRequest{Health: `kstatus: {enabled: true, exclude: [{output: "store"}]}`})
			Expect(res.Healthy).To(BeTrue())
		})

		It("skips an object by group, kind and name", func() {
			res := statusOf(ctx(), &StatusRequest{Health: `kstatus: {enabled: true, exclude: [{group: "s3.aws.example.com", kind: "Bucket", name: "photos"}]}`})
			Expect(res.Healthy).To(BeTrue())
		})

		It("matches only when every field it sets matches", func() {
			res := statusOf(ctx(), &StatusRequest{Health: `kstatus: {enabled: true, exclude: [{kind: "Bucket", name: "other"}]}`})
			Expect(res.Healthy).To(BeFalse())
		})

		It("leaves an excluded output out of what customStatus sees", func() {
			res := statusOf(ctx(), &StatusRequest{
				Health: `kstatus: {enabled: true, exclude: [{output: "store"}]}`,
				Custom: `message: "\(len([for k, _ in context.status.kstatus.outputs {k}]))"`,
			})
			Expect(res.Message).To(Equal("0"))
		})
	})

	Context("a block written wrongly", func() {
		It("is unhealthy, naming an unknown key", func() {
			res, _ := GetStatus(objectsContext(configMap("settings"), nil), &StatusRequest{Health: "isHealth: true\nkstatus: {enabled: true, strcit: true}"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(ContainSubstring(`unknown field "strcit"`))
		})

		It("is unhealthy for the true shorthand", func() {
			res, _ := GetStatus(objectsContext(configMap("settings"), nil), &StatusRequest{Health: "isHealth: true\nkstatus: true"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(ContainSubstring("kstatus must be a block"))
		})

		It("is unhealthy for an exclude entry that matches on nothing", func() {
			res, _ := GetStatus(objectsContext(configMap("settings"), nil), &StatusRequest{Health: "isHealth: true\nkstatus: {enabled: true, exclude: [{}]}"})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(ContainSubstring("kstatus.exclude[0]"))
		})
	})

	Context("down an inheritance chain", func() {
		parent := Snippets{Health: "kstatus: enabled: true"}

		It("keeps the parent's check for a child that says nothing about health", func() {
			res := statusOf(unready(), &StatusRequest{Ancestors: []Snippets{parent}})
			Expect(res.Healthy).To(BeFalse())
		})

		It("keeps the parent's check for a child that adds isHealth", func() {
			res := statusOf(unready(), &StatusRequest{Health: "isHealth: true", Ancestors: []Snippets{parent}})
			Expect(res.Healthy).To(BeFalse())
		})

		It("drops the parent's check for a child that replaces its health", func() {
			res := statusOf(unready(), &StatusRequest{Health: "$inherit: false\nisHealth: true", Ancestors: []Snippets{parent}})
			Expect(res.Healthy).To(BeTrue())
			Expect(res.Message).To(BeEmpty())
		})

		It("applies a child's own block over a parent with none", func() {
			res := statusOf(unready(), &StatusRequest{Health: "kstatus: enabled: true", Ancestors: []Snippets{{Health: "isHealth: true"}}})
			Expect(res.Healthy).To(BeFalse())
			Expect(res.Message).To(Equal("output (Bucket/photos): waiting for the bucket"))
		})
	})
})

var _ = Describe("ValidateKStatusPolicy", func() {
	DescribeTable("accepts",
		func(policy string) { Expect(ValidateKStatusPolicy(policy)).To(Succeed()) },
		Entry("no block", "isHealth: true"),
		Entry("a full block", `kstatus: {enabled: true, strict: false, exclude: [{output: "cfg"}, {group: "g", kind: "K", name: "n"}]}`),
		Entry("a block from a parameter", "if parameter.kstatus != _|_ {\n\tkstatus: parameter.kstatus\n}"),
		Entry("a policy that does not parse, left to the template check", "isHealth: ("),
	)

	DescribeTable("refuses",
		func(policy, want string) {
			err := ValidateKStatusPolicy(policy)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(want))
		},
		Entry("an unknown key", "kstatus: {enabled: true, strcit: true}", `unknown field "strcit"`),
		Entry("an unknown key inside an if", "if true {\n\tkstatus: {enabld: true}\n}", `unknown field "enabld"`),
		Entry("an unknown exclude key", `kstatus: {enabled: true, exclude: [{output: "a", nmae: "b"}]}`, `unknown field "nmae"`),
		Entry("the true shorthand", "kstatus: true", "kstatus must be a block"),
		Entry("an empty exclude entry", "kstatus: {enabled: true, exclude: [{}]}", "kstatus.exclude[0]"),
		// CUE's parser recurses once per level, so a policy this deep is refused
		// before it is parsed; one deep enough would overflow the stack.
		Entry("a policy nested too deeply to parse", "kstatus: {enabled: true}\nx: "+
			strings.Repeat("[", nesting.MaxDepth+1)+strings.Repeat("]", nesting.MaxDepth+1), "nested deeper than 1000 levels"),
	)
})

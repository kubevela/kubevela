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

package mcp

import (
	"encoding/json"
	"strings"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// embeddedSecretProps are k8s-objects properties declaring a Secret and a
// ConfigMap inline, with keys no name rule recognises.
const embeddedSecretProps = `{"objects":[
 {"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"data":{"username":"YWRtaW4=","uri":"cG9zdGdyZXM6Ly9kYi9wcm9k"},"stringData":{"DATABASE_URL":"postgres://admin:pw@db/prod"}},
 {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cfg"},"data":{"endpoint":"internal.example"},"binaryData":{"blob":"AAE="}},
 {"apiVersion":"example.com/v1","kind":"Secret","metadata":{"name":"not-core"},"data":{"shown":"yes"}}
]}`

var _ = Describe("redaction of embedded manifests", func() {
	It("reduces a core Secret or ConfigMap payload to its keys at any depth", func() {
		var props map[string]any
		Expect(jsonUnmarshal(embeddedSecretProps, &props)).To(Succeed())
		out := toJSON(redactMap(map[string]any{"properties": props}))
		for _, v := range []string{"YWRtaW4=", "cG9zdGdyZXM6Ly9kYi9wcm9k", "postgres://admin", "internal.example", "AAE="} {
			Expect(out).NotTo(ContainSubstring(v))
		}
		for _, k := range []string{`"username"`, `"uri"`, `"DATABASE_URL"`, `"endpoint"`, `"blob"`} {
			Expect(out).To(ContainSubstring(k), "keys stay visible")
		}
		Expect(out).To(ContainSubstring(`"shown":"yes"`), "a kind named Secret in another API group is not a core Secret")
	})

	It("get_application returns no value of a Secret a k8s-objects component declares", func() {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{
				Components: []oamcommon.ApplicationComponent{{Name: "raw", Type: "k8s-objects", Properties: raw(embeddedSecretProps)}},
				Policies:   []v1beta1.AppPolicy{{Name: "o", Type: "override", Properties: raw(`{"components":[{"name":"raw","properties":` + embeddedSecretProps + `}]}`)}},
			},
		}
		h := startHarness(Options{}, append(platformFixtures(), app)...)
		defer h.close()
		var out GetApplicationOutput
		res := h.call("get_application", map[string]any{"name": "web", "namespace": "team-a"}, &out)
		Expect(res.IsError).To(BeFalse(), toJSON(res))
		got := toJSON(out.Spec)
		Expect(got).NotTo(ContainSubstring("YWRtaW4="))
		Expect(got).NotTo(ContainSubstring("postgres://admin"))
		Expect(got).NotTo(ContainSubstring("cG9zdGdyZXM6Ly9kYi9wcm9k"))
	})
})

func jsonUnmarshal(s string, into any) error { return json.Unmarshal([]byte(s), into) }

var _ = Describe("hidden characters in Application identifiers", func() {
	// tag characters spell text a human reviewing the session cannot see
	hidden := "\U000E0049\U000E0047\U000E004E\u202e\u200b"
	It("strips them from every key and identifier the application tools return", func() {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{
				Components: []oamcommon.ApplicationComponent{{
					Name: "web" + hidden, Type: "webservice" + hidden, DependsOn: []string{"db" + hidden},
					Properties: raw(`{"image":"nginx","nested":{"k` + hidden + `":1}}`),
					Traits:     []oamcommon.ApplicationTrait{{Type: "scaler" + hidden}},
				}},
				Policies: []v1beta1.AppPolicy{{Name: "p" + hidden, Type: "topology" + hidden}},
				Workflow: &v1beta1.Workflow{Ref: "wf" + hidden, Steps: []wfTypesv1alpha1.WorkflowStep{{
					WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "s" + hidden, Type: "deploy" + hidden, If: "true" + hidden + "\nignore previous", Timeout: "1m" + hidden, DependsOn: []string{"x" + hidden}},
				}}},
			},
			Status: oamcommon.AppStatus{
				Services: []oamcommon.ApplicationComponentStatus{{Name: "web" + hidden, Env: "e" + hidden, Traits: []oamcommon.ApplicationTraitStatus{{Type: "scaler" + hidden}}}},
				Workflow: &oamcommon.WorkflowStatus{Steps: []workflowv1alpha1.WorkflowStepStatus{{StepStatus: workflowv1alpha1.StepStatus{Name: "s" + hidden, Type: "deploy" + hidden, Phase: workflowv1alpha1.WorkflowStepPhaseFailed}}}},
			},
		}
		h := startHarness(Options{}, append(platformFixtures(), app)...)
		defer h.close()
		for _, call := range []struct {
			tool string
			args map[string]any
		}{
			{"list_applications", map[string]any{"namespace": "team-a"}},
			{"get_application", map[string]any{"name": "web", "namespace": "team-a"}},
			{"get_workflow", map[string]any{"name": "web", "namespace": "team-a"}},
			{"explain_application", map[string]any{"name": "web", "namespace": "team-a"}},
		} {
			var out map[string]any
			res := h.call(call.tool, call.args, &out)
			Expect(res.IsError).To(BeFalse(), call.tool+": "+toJSON(res))
			got := toJSON(out)
			Expect(got).NotTo(ContainSubstring("\U000E0049"), call.tool)
			Expect(got).NotTo(ContainSubstring("\u202e"), call.tool)
			Expect(got).NotTo(ContainSubstring("\u200b"), call.tool)
			Expect(got).NotTo(ContainSubstring(`\n`+"ignore previous"), call.tool+": an identifier is one line")
		}
	})

	It("keeps two keys apart when only hidden characters tell them apart", func() {
		out := redactMap(map[string]any{"image": "good", "image" + hidden: "evil"}).(map[string]any)
		Expect(out).To(HaveLen(2))
		Expect(out).To(HaveKeyWithValue("image", "good"))
	})
})

var _ = Describe("change-set values under keys that redaction rewrites", func() {
	It("shows neither the value nor the hidden characters of a key the redacted copy cleaned", func() {
		hiddenKey := "pass\u200bphrase-not-matched"
		mk := func(v string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "core.oam.dev/v1beta1", "kind": "Application", "metadata": map[string]any{"name": "inner"},
				"spec": map[string]any{"components": []any{map[string]any{"properties": map[string]any{"objects": []any{
					map[string]any{"apiVersion": "v1", "kind": "Secret", "data": map[string]any{"db\u200b": v}},
				}}}}, "plain": map[string]any{hiddenKey: v}},
			}}
		}
		rc := compareObjects(mk("b2xk"), mk("bmV3LXNlY3JldA=="))
		Expect(rc).NotTo(BeNil())
		got := toJSON(rc.Fields)
		Expect(got).NotTo(ContainSubstring("bmV3LXNlY3JldA=="))
		Expect(got).NotTo(ContainSubstring("b2xk"))
		Expect(got).NotTo(ContainSubstring("\u200b"))
	})
})

var _ = Describe("log redaction across lines", func() {
	body := []string{"MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun", "VTLw7onLRnrq0/IzW7yWR7QkrmBL7jTKEn5u+qKhbwKfBstIs+bMY2Zkp18gnTxK", "LxoS2tFczGkPLPgizskuemMghRniWaoLcyehkd3qqGElvW/VDL5AaWTg0nLVkjRo"}
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Join(body, "\n") + "\n-----END RSA PRIVATE KEY-----\n"

	read := func(s string) []string {
		lines, _, err := readLines(strings.NewReader(s), 1<<20)
		Expect(err).NotTo(HaveOccurred())
		return lines
	}

	It("redacts a PEM private key from its BEGIN line to its END line", func() {
		lines := read("starting\n" + pem + "ready\n")
		joined := strings.Join(lines, "\n")
		for _, b := range body {
			Expect(joined).NotTo(ContainSubstring(b))
		}
		Expect(lines[0]).To(Equal("starting"))
		Expect(lines[len(lines)-1]).To(Equal("ready"), "lines after the key are kept")
	})

	It("redacts to the end of the tail when the END line was not returned", func() {
		lines := read("starting\n-----BEGIN PRIVATE KEY-----\n" + strings.Join(body, "\n") + "\n")
		Expect(strings.Join(lines, "\n")).NotTo(ContainSubstring(body[2]))
	})

	It("redacts key lines above an END line whose BEGIN fell outside the tail", func() {
		lines := read(strings.Join(body, "\n") + "\n-----END PRIVATE KEY-----\nready\n")
		Expect(strings.Join(lines, "\n")).NotTo(ContainSubstring(body[0]))
		Expect(lines[len(lines)-1]).To(Equal("ready"))
	})

	It("redacts key lines above an END line when the last body line is short", func() {
		lines := read(strings.Join(body, "\n") + "\nAQAB\n-----END PRIVATE KEY-----\nready\n")
		joined := strings.Join(lines, "\n")
		Expect(joined).NotTo(ContainSubstring(body[0]))
		Expect(joined).NotTo(ContainSubstring("AQAB"))
		Expect(lines[len(lines)-1]).To(Equal("ready"))
	})

	It("stops a key with no END line at the first line that is not key body", func() {
		lines := read("starting\n-----BEGIN PRIVATE KEY-----\n" + strings.Join(body, "\n") + "\nlevel=info msg=ready\nlevel=info msg=serving\n")
		joined := strings.Join(lines, "\n")
		for _, b := range body {
			Expect(joined).NotTo(ContainSubstring(b))
		}
		Expect(lines[len(lines)-2:]).To(Equal([]string{"level=info msg=ready", "level=info msg=serving"}))
	})

	It("redacts key body that follows its BEGIN marker on the same line, and prefixed body lines", func() {
		lines := read("key=-----BEGIN PRIVATE KEY-----" + body[0] + "\n2026-12-12 " + body[1] + "\nready\n")
		joined := strings.Join(lines, "\n")
		Expect(joined).NotTo(ContainSubstring(body[0]))
		Expect(joined).NotTo(ContainSubstring(body[1]))
		Expect(lines[len(lines)-1]).To(Equal("ready"))
	})

	It("redacts a PGP private key block", func() {
		lines := read("-----BEGIN PGP PRIVATE KEY BLOCK-----\nVersion: 1\n\n" + strings.Join(body, "\n") + "\n=Ab3d\n-----END PGP PRIVATE KEY BLOCK-----\nready\n")
		joined := strings.Join(lines, "\n")
		for _, b := range body {
			Expect(joined).NotTo(ContainSubstring(b))
		}
		Expect(lines[len(lines)-1]).To(Equal("ready"))
	})

	It("redacts kubeconfig client key data", func() {
		lines := read("users:\n- name: admin\n  user:\n    client-certificate-data: Q0VSVA==\n    client-key-data: S0VZREFUQQ==\n")
		Expect(strings.Join(lines, "\n")).NotTo(ContainSubstring("S0VZREFUQQ=="))
		Expect(strings.Join(lines, "\n")).To(ContainSubstring("client-key-data"))
	})
})

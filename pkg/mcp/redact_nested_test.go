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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

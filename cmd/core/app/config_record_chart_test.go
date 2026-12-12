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

package app

import (
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// managerRole renders the chart with values and returns the :manager ClusterRole, which the
// chart binds to vela-core's service account when authentication is on.
func managerRole(values map[string]interface{}) *rbacv1.ClusterRole {
	rendered, err := render(values)
	Expect(err).NotTo(HaveOccurred())
	for _, manifest := range rendered {
		for _, doc := range strings.Split(manifest, "\n---") {
			role := &rbacv1.ClusterRole{}
			if yaml.Unmarshal([]byte(doc), role) != nil || role.Kind != "ClusterRole" {
				continue
			}
			if strings.HasSuffix(role.Name, ":manager") {
				return role
			}
		}
	}
	Fail("the chart renders no :manager ClusterRole")
	return nil
}

// allows reports whether a rule of role grants verb on the named object, matching as the API
// server's RBAC authorizer does: "*" matches any group, resource or verb, and an empty
// resourceNames matches every name.
func allows(role *rbacv1.ClusterRole, group, resource, name, verb string) bool {
	match := func(list []string, v string) bool { return slices.Contains(list, "*") || slices.Contains(list, v) }
	for _, rule := range role.Rules {
		if match(rule.APIGroups, group) && match(rule.Resources, resource) && match(rule.Verbs, verb) &&
			(len(rule.ResourceNames) == 0 || slices.Contains(rule.ResourceNames, name)) {
			return true
		}
	}
	return false
}

var _ = Describe("The chart's manager role under authentication", func() {
	authentication := func(appConversion bool) map[string]interface{} {
		return map[string]interface{}{
			"authentication":    map[string]interface{}{"enabled": true},
			"admissionWebhooks": map[string]interface{}{"appConversion": map[string]interface{}{"enabled": appConversion}},
		}
	}

	DescribeTable("lets vela-core read when the Config CRD was created, which dates the config upgrade record",
		func(appConversion bool) {
			role := managerRole(authentication(appConversion))
			Expect(allows(role, "apiextensions.k8s.io", "customresourcedefinitions", "configs.config.oam.dev", "get")).To(BeTrue())
		},
		Entry("with Application conversion on", true),
		Entry("with Application conversion off", false),
	)

	It("grants only get on the Config CRD, and reads no other CustomResourceDefinition than it did", func() {
		role := managerRole(authentication(false))
		for _, verb := range []string{"list", "watch", "create", "update", "patch", "delete"} {
			Expect(allows(role, "apiextensions.k8s.io", "customresourcedefinitions", "configs.config.oam.dev", verb)).To(BeFalse(), verb)
		}
		Expect(allows(role, "apiextensions.k8s.io", "customresourcedefinitions", "applications.core.oam.dev", "get")).To(BeFalse(),
			"the Application CRD is read only for Application conversion")
		Expect(allows(role, "apiextensions.k8s.io", "customresourcedefinitions", "workflowruns.core.oam.dev", "get")).To(BeFalse())
	})
})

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

package accessrules

import (
	"fmt"
	"strings"
	"testing"

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// benchSet is n cluster-scoped and n namespace rules, none of which match
// team-x, so a miss walks every rule: the worst case.
func benchSet(b *testing.B, n int) *Set {
	var cluster, access []string
	for i := range n {
		cluster = append(cluster, fmt.Sprintf(`{"name":"c%d","namespaces":{"matchLabels":{"tier":"t%d"},"names":["team-%d-*"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io","*.aws.upbound.io"]}`, i, i, i))
		access = append(access, fmt.Sprintf(`{"name":"a%d","namespaces":{"names":["shop-%d-*"]},"readableFrom":{"namespaces":{"matchLabels":{"tier":"t%d"}},"except":["ConfigMap.v1"]}}`, i, i, i))
	}
	c, err := Parse("vela-system", "c", TemplateClusterScopedAccess, []byte(`{"rules":[`+strings.Join(cluster, ",")+`]}`))
	if err != nil {
		b.Fatal(err)
	}
	a, err := Parse("vela-system", "a", TemplateNamespaceAccess, []byte(`{"rules":[`+strings.Join(access, ",")+`]}`))
	if err != nil {
		b.Fatal(err)
	}
	return NewSet(c, a)
}

func BenchmarkRules(b *testing.B) {
	app := Namespace{Name: "team-x", Labels: map[string]string{"tier": "none"}}
	target := Namespace{Name: "shop-x"}
	for _, n := range []int{0, 10, 100, 1000} {
		s := benchSet(b, n)
		b.Run(fmt.Sprintf("ClusterScoped/miss/%d", n), func(b *testing.B) {
			for b.Loop() {
				s.ClusterScoped(now, renderscope.Write, app, clusterRole)
			}
		})
		b.Run(fmt.Sprintf("CrossNamespace/miss/%d", n), func(b *testing.B) {
			for b.Loop() {
				s.CrossNamespace(now, renderscope.Read, app, target, deployment)
			}
		})
	}
}

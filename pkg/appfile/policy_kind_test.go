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

package appfile

import (
	"context"
	"os"
	"regexp"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// IsBuiltinPolicyType must agree with the switch that decides which policies are
// rendered, or a policy would be given expression rules meant for the other kind.
//
// Read from the source rather than restated, because a type added to the switch
// and not here is exactly the drift that would go unnoticed - the policy would be
// treated as rendered and handed a resolver it never uses.
func TestBuiltinPolicyTypesMatchParser(t *testing.T) {
	src, err := os.ReadFile("parser.go")
	if err != nil {
		t.Fatalf("reading parser.go: %v", err)
	}
	for _, parser := range []string{"parsePolicies", "parsePoliciesFromRevision"} {
		t.Run(parser, func(t *testing.T) { requireBuiltinPolicyTypes(t, src, parser) })
	}
}

// requireBuiltinPolicyTypes fails unless the switch in the named function of src
// lists the types in builtinPolicyTypes and no others.
func requireBuiltinPolicyTypes(t *testing.T, src []byte, parser string) {
	t.Helper()
	fn := regexp.MustCompile(`(?s)func \(p \*Parser\) ` + parser + `\(.*?\n}`).Find(src)
	if fn == nil {
		t.Fatalf("could not find %s", parser)
	}

	var inSwitch []string
	for _, m := range regexp.MustCompile(`case v1alpha1\.(\w+):`).FindAllSubmatch(fn, -1) {
		inSwitch = append(inSwitch, string(m[1]))
	}
	if len(inSwitch) == 0 {
		t.Fatal("found no cases; the test has lost track of the switch")
	}

	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`v1alpha1\.(\w+):\s+true`).FindAllSubmatch(
		mustRead(t, "policy_kind.go"), -1) {
		declared[string(m[1])] = true
	}

	var missing, extra []string
	seen := map[string]bool{}
	for _, name := range inSwitch {
		seen[name] = true
		if !declared[name] {
			missing = append(missing, name)
		}
	}
	for name := range declared {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("%s treats %v as built-in but builtinPolicyTypes does not; "+
			"they would be given the rendered policy's expression rules", parser, missing)
	}
	if len(extra) > 0 {
		t.Errorf("builtinPolicyTypes lists %v but %s renders them; "+
			"their expressions would be substituted twice", extra, parser)
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return b
}

// An Application pinned to a revision is parsed from it on every reconcile, and
// a built-in policy has no PolicyDefinition there to be found.
func TestParsePoliciesFromRevisionAcceptsBuiltinTypes(t *testing.T) {
	p := NewApplicationParser(fake.NewClientBuilder().WithScheme(common2.Scheme).Build())
	for policyType := range builtinPolicyTypes {
		t.Run(policyType, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ns"},
				Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{
					Name: "p", Type: policyType, Properties: &runtime.RawExtension{Raw: []byte(`{}`)},
				}}},
			}
			af := &Appfile{Name: "a", Namespace: "ns", app: app, AppRevision: &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "a-v1"}}}
			require.NoError(t, p.parsePoliciesFromRevision(context.Background(), af))
			require.Empty(t, af.ParsedPolicies, "a built-in policy renders nothing")
		})
	}
}

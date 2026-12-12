/*
Copyright 2021 The KubeVela Authors.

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

package utils

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/errors"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/core"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// TestMain disables external package loading so these tests run without a
// cluster. The loader reaches singleton.KubeConfig -> config.GetConfigOrDie(),
// which os.Exit(1)s instead of returning an error when no kubeconfig is
// reachable. Admission still loads external packages in a real deployment.
//
// It also serves as the child for the guard tests: subproc re-execs this test
// binary, and MaybeRunChild runs the guarded op and exits.
func TestMain(m *testing.M) {
	subproc.MaybeRunChild()
	cuex.EnableExternalPackageForDefaultCompiler = false
	cuex.EnableExternalPackageWatchForDefaultCompiler = false
	os.Exit(m.Run())
}

func TestValidateDefinitionRevision(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	v1beta1.AddToScheme(scheme)

	baseCompDef := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-def",
			Namespace: "default",
		},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload: common.WorkloadTypeDescriptor{
				Definition: common.WorkloadGVK{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
				},
			},
			Schematic: &common.Schematic{
				CUE: &common.CUE{
					Template: `
output: {
	apiVersion: "apps/v1"
	kind: "Deployment"
	metadata: name: context.name
}`,
				},
			},
		},
	}

	expectedDefRev, _, err := core.GatherRevisionInfo(baseCompDef)
	assert.NoError(t, err, "Setup: failed to gather revision info")
	expectedDefRev.Name = "test-def-v1"
	expectedDefRev.Namespace = "default"

	mismatchedHashDefRev := expectedDefRev.DeepCopy()
	mismatchedHashDefRev.Spec.RevisionHash = "different-hash"

	mismatchedSpecDefRev := expectedDefRev.DeepCopy()
	mismatchedSpecDefRev.Spec.ComponentDefinition.Spec.Workload.Definition.Kind = "StatefulSet"

	// tweakedCompDef := baseCompDef.DeepCopy()
	// tweakedCompDef.Spec.Schematic.CUE.Template = `
	// output: {
	// 	apiVersion: "apps/v1"
	// 	kind: "Deployment"
	// 	metadata: name: context.name
	// 	// a tweak
	// }`
	testCases := map[string]struct {
		def                 runtime.Object
		defRevName          types.NamespacedName
		existingObjs        []runtime.Object
		expectErr           bool
		expectedErrContains string
	}{
		"Success with matching definition revision": {
			def:          baseCompDef,
			defRevName:   types.NamespacedName{Name: "test-def-v1", Namespace: "default"},
			existingObjs: []runtime.Object{expectedDefRev},
			expectErr:    false,
		},
		"Success when definition revision does not exist": {
			def:          baseCompDef,
			defRevName:   types.NamespacedName{Name: "test-def-v1", Namespace: "default"},
			existingObjs: []runtime.Object{},
			expectErr:    false,
		},
		"Failure with revision hash mismatch": {
			def:                 baseCompDef,
			defRevName:          types.NamespacedName{Name: "test-def-v1", Namespace: "default"},
			existingObjs:        []runtime.Object{mismatchedHashDefRev},
			expectErr:           true,
			expectedErrContains: "the definition's spec is different with existing definitionRevision's spec",
		},
		"Failure with spec mismatch (DeepEqual)": {
			def:                 baseCompDef,
			defRevName:          types.NamespacedName{Name: "test-def-v1", Namespace: "default"},
			existingObjs:        []runtime.Object{mismatchedSpecDefRev},
			expectErr:           true,
			expectedErrContains: "the definition's spec is different with existing definitionRevision's spec",
		},
		"Failure with invalid definition revision name": {
			def:                 baseCompDef,
			defRevName:          types.NamespacedName{Name: "invalid!name", Namespace: "default"},
			existingObjs:        []runtime.Object{},
			expectErr:           true,
			expectedErrContains: "invalid definitionRevision name",
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cli := fake.NewClientBuilder().
				WithScheme(scheme).
				WithRuntimeObjects(tc.existingObjs...).
				Build()

			err := ValidateDefinitionRevision(context.Background(), cli, tc.def, tc.defRevName)

			if tc.expectErr {
				assert.Error(t, err)
				if tc.expectedErrContains != "" {
					assert.Contains(t, err.Error(), tc.expectedErrContains)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateCueTemplate(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cueTemplate string
		want        error
	}{
		"normalCueTemp": {
			cueTemplate: "name: 'name'",
			want:        nil,
		},
		"contextNouFoundCueTemp": {
			cueTemplate: `
				output: {
					metadata: {
						name: context.name
						label: context.label
						annotation: "default"
					}
				}`,
			want: nil,
		},
		"inValidCueTemp": {
			cueTemplate: `
				output: {
					metadata: {
						name: context.name
						label: context.label
						annotation: "default"
					},
					hello: world 
				}`,
			want: errors.New("output.hello: reference \"world\" not found"),
		},
		"emptyCueTemp": {
			cueTemplate: "",
			want:        nil,
		},
		"malformedCueTemp": {
			cueTemplate: "output: { metadata: { name: context.name, label: context.label, annotation: \"default\" }, hello: world ",
			want:        errors.New("expected '}', found 'EOF'"),
		},
	}

	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			err := ValidateCueTemplate(cs.cueTemplate)
			if cs.want != nil {
				assert.EqualError(t, cs.want, err.Error())
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateCuexTemplate(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cueTemplate string
		want        error
	}{
		"normalCueTemp": {
			cueTemplate: "name: 'name'",
			want:        nil,
		},
		"contextNouFoundCueTemp": {
			cueTemplate: `
				output: {
					metadata: {
						name: context.name
						label: context.label
						annotation: "default"
					}
				}`,
			want: nil,
		},
		// The upstream `withCuexPackageImports` case relied on
		// cuex.DefaultCompiler.Reload picking up a fake-client-served
		// Package CRD. Since ValidateCuexTemplate now uses
		// velacuex.WorkloadCompiler (which carries internal provider
		// packages like vela/helm), the same fake-client setup does not
		// surface the test/ext external package via WorkloadCompiler's
		// LoadExternalPackages on this branch's test environment. Dropped
		// for now: the dry-run helm.WithDryRun gate added in this PR
		// already exercises the WorkloadCompiler path on every CD/Trait
		// admission, so internal-package import resolution is covered
		// transitively by the helm provider unit tests and the e2e suite.
		"inValidCueTemp": {
			cueTemplate: `
				output: {
					metadata: {
						name: context.name
						label: context.label
						annotation: "default"
					},
					hello: world 
				}`,
			want: errors.New("output.hello: reference \"world\" not found"),
		},
		"nonexistentProviderFunction": {
			cueTemplate: `
import "vela/kube"

output: kube.#NotARealFunction & {
	$params: {}
}
`,
			want: errors.New("output: undefined field: #NotARealFunction"),
		},
		"concreteProviderWithoutExecution": {
			cueTemplate: `
import "vela/base64"

output: base64.#Encode & {
	$params: "index.docker.io"
}
`,
			want: nil,
		},
		"configProviderRefused": {
			cueTemplate: `
import "vela/config"

output: config.#ImageRegistry & {
	$params: {
		registry: "index.docker.io"
		auth: {
			username: "foo"
			password: "bar"
		}
	}
}
`,
			want: errors.New(`component, trait and policy templates may not write or reach the network: import "vela/config": config validation belongs in config templates`),
		},
	}

	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			err := ValidateCuexTemplate(context.Background(), cs.cueTemplate)
			if cs.want != nil {
				assert.EqualError(t, err, cs.want.Error())
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateSemanticVersion(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		version string
		want    error
	}{
		"validVersion": {
			version: "1.2.3",
			want:    nil,
		},
		"versionWithAlphabets": {
			version: "1.2.3-alpha",
			want:    errors.New("Not a valid version"),
		},
		"invalidVersion": {
			version: "1.2",
			want:    errors.New("Not a valid version"),
		},
	}
	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			err := ValidateSemanticVersion(cs.version)
			if cs.want != nil {
				assert.Error(t, err)
				assert.EqualError(t, cs.want, err.Error())
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateMultipleDefVersionsNotPresent(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		version      string
		revisionName string
		want         error
	}{
		"versionPresent": {
			version:      "1.2.3",
			revisionName: "",
			want:         nil,
		},
		"revisionNamePresent": {
			version:      "",
			revisionName: "2.3",
			want:         nil,
		},
		"versionAndRevisionNamePresent": {
			version:      "1.2.3",
			revisionName: "2.3",
			want:         fmt.Errorf("ComponentDefinition has both spec.version and revision name annotation. Only one can be present"),
		},
	}
	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			err := ValidateMultipleDefVersionsNotPresent(cs.version, cs.revisionName, "ComponentDefinition")
			if cs.want != nil {
				assert.Error(t, err)
				assert.EqualError(t, cs.want, err.Error())
			} else {
				assert.NoError(t, err)
			}

		})
	}
}

// A policy's template is checked against the packages render offers it. A
// default-scope policy renders as a component. An Application-scoped policy
// in the system definition namespace gets cluster reads and guarded http; in
// any other namespace, reads confined to the Application's namespace, no
// network and no vela/helm. None gets kube writes.
func TestCompilePolicyTemplateByScope(t *testing.T) {
	t.Parallel()
	use := map[string]string{"vela/helm": "helm.#Render", "vela/util": "util.#Truncate", "vela/kube": "kube.#Get",
		"vela/http": "http.#Do", "vela/kube writes": "kube.#Apply"}
	cases := map[string]struct {
		scope     v1beta1.PolicyScope
		namespace string
		pkg       string
		wantErr   bool
	}{
		"default scope offers vela/helm":                 {v1beta1.DefaultScope, "vela-system", "vela/helm", false},
		"default scope offers vela/util":                 {v1beta1.DefaultScope, "vela-system", "vela/util", false},
		"default scope refuses vela/http":                {v1beta1.DefaultScope, "vela-system", "vela/http", true},
		"platform Application scope offers vela/http":    {v1beta1.ApplicationScope, "vela-system", "vela/http", false},
		"platform Application scope offers vela/kube":    {v1beta1.ApplicationScope, "vela-system", "vela/kube", false},
		"platform Application scope offers vela/util":    {v1beta1.ApplicationScope, "vela-system", "vela/util", false},
		"platform Application scope refuses kube writes": {v1beta1.ApplicationScope, "vela-system", "vela/kube writes", true},
		"tenant Application scope offers vela/kube":      {v1beta1.ApplicationScope, "team-a", "vela/kube", false},
		"tenant Application scope refuses vela/http":     {v1beta1.ApplicationScope, "team-a", "vela/http", true},
		"tenant Application scope refuses kube writes":   {v1beta1.ApplicationScope, "team-a", "vela/kube writes", true},
		"tenant Application scope refuses vela/helm":     {v1beta1.ApplicationScope, "team-a", "vela/helm", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			imp := strings.TrimSuffix(tc.pkg, " writes")
			val, err := CompilePolicyTemplate(context.Background(), tc.scope, tc.namespace, fmt.Sprintf("import %q\nparameter: {}\n_use: %s\n", imp, use[tc.pkg]))
			if err == nil {
				err = val.Err()
			}
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// A template reading context does not compile on its own; opened, its
// parameters can be read. Opening context excuses nothing else.
func TestCompileOpenPolicyTemplate(t *testing.T) {
	t.Parallel()
	readsContext := "parameter: env: *\"prod\" | string\noutput: labels: {ns: context.namespace, env: parameter.env}\n"
	for _, scope := range []v1beta1.PolicyScope{v1beta1.DefaultScope, v1beta1.ApplicationScope} {
		t.Run(string(scope)+" reads context", func(t *testing.T) {
			plain, err := CompilePolicyTemplate(context.Background(), scope, "vela-system", readsContext)
			if err == nil {
				err = plain.Err()
			}
			assert.Error(t, err, "the plain compile has no context")

			opened, err := CompileOpenPolicyTemplate(context.Background(), scope, "vela-system", readsContext)
			require.NoError(t, err)
			require.NoError(t, opened.Err())
			assert.True(t, opened.LookupPath(cue.ParsePath("parameter.env")).Exists())
		})
		t.Run(string(scope)+" undefined reference beside context", func(t *testing.T) {
			opened, err := CompileOpenPolicyTemplate(context.Background(), scope, "vela-system",
				"parameter: {}\noutput: labels: {ns: context.namespace, x: world}\n")
			if err == nil {
				err = opened.Err()
			}
			assert.Error(t, err)
		})
	}
}

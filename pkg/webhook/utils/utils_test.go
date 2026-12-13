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
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/core"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/logging"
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
		"contextInTopLevelIf": {
			cueTemplate: `
				if context.name == "x" {
					output: {kind: "ConfigMap"}
				}`,
			want: nil,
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
		// The upstream `withCuexPackageImports` case needed a fake-client-served
		// Package CRD, which TestMain's external-package opt-out rules out.
		// TestValidateWorkflowStepCuexTemplate covers import resolution instead.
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

func TestValidateWorkflowStepCuexTemplate(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cueTemplate string
		wantErr     string
	}{
		"velaOpImportIsAccepted": {
			cueTemplate: `
import "vela/op"

wait: op.#ConditionalWait & {
	continue: true
}`,
		},
		"velaKubeImportIsAccepted": {
			cueTemplate: `
import "vela/kube"

output: kube.#Read & {
	$params: value: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {
			name:      "cm"
			namespace: "default"
		}
	}
}`,
		},
		"unusedImportIsRejected": {
			cueTemplate: `
import "vela/kube"

parameter: {
	name: string
}`,
			wantErr: `imported and not used: "vela/kube"`,
		},
		"unknownPackageIsRejected": {
			cueTemplate: `
import "vela/doesnotexist"

output: doesnotexist.#Foo`,
			wantErr: `builtin package "vela/doesnotexist" undefined`,
		},
		// Arguments stay type-checked even though the function never runs:
		// package schemas resolve during BuildInstance, before resolution.
		"badProviderArgIsRejected": {
			cueTemplate: `
import "vela/kube"

output: kube.#Read & {
	$params: value: 12345
}`,
			wantErr: "output.$params.value: conflicting values 12345 and {...} (mismatched types int and struct)",
		},
		// depends-on-app guards on an unresolved $returns like this. With
		// resolution disabled the comprehension stays unevaluated, not failed.
		"returnsGuardStaysIncomplete": {
			cueTemplate: `
import "vela/kube"

dependsOn: kube.#Read & {
	$params: value: {
		apiVersion: "core.oam.dev/v1beta1"
		kind:       "Application"
		metadata: {
			name:      "app"
			namespace: "default"
		}
	}
}
load: {
	if dependsOn.$returns.err != _|_ {
		found: true
	}
}`,
		},
		// context is filled in at run time, so a reference to it is not an
		// error at admission, wherever it sits.
		"contextInFieldIsAccepted": {
			cueTemplate: `
parameter: {}
msg: context.name`,
		},
		"contextInTopLevelIfIsAccepted": {
			cueTemplate: `
parameter: {}
if context.name == "x" {
	msg: "hit"
}`,
		},
		"contextComparedInTopLevelIfIsAccepted": {
			cueTemplate: `
parameter: {
	session: *"" | string
}
if parameter.session != context.stepSessionID {
	msg: "new session"
}`,
		},
		// context is left untyped: any field the run time fills in may be read.
		"contextFieldOutsideTheRegistryIsAccepted": {
			cueTemplate: `
parameter: {}
msg: "\(context.stepName)-\(context.spanID)"`,
		},
		"runTimeContextFieldsAreAccepted": {
			cueTemplate: `
parameter: {}
msg: "\(context.cluster)-\(context.revision)-\(context.replicaKey)"
components: context.components`,
		},
		"contextAddedToByTheTemplateIsAccepted": {
			cueTemplate: `
parameter: {}
context: extra: "x"
msg: context.extra`,
		},
		"contextMapLookupInTopLevelIfIsAccepted": {
			cueTemplate: `
parameter: {}
if context.appLabels["tier"] == "gold" {
	msg: "gold"
}`,
		},
		"otherMissingReferenceInTopLevelIfIsRejected": {
			cueTemplate: `
parameter: {}
if contxt.name == "x" {
	msg: "hit"
}`,
			wantErr: `reference "contxt" not found`,
		},
	}

	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			err := ValidateWorkflowStepCuexTemplate(context.Background(), cs.cueTemplate)
			if cs.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			// require, not assert: a nil err would panic in err.Error() below
			// and bury the real "expected an error" failure.
			require.Error(t, err)
			assert.Contains(t, err.Error(), cs.wantErr)
		})
	}
}

// Admission must not read from a cluster or fetch a chart as a side effect of
// a definition being submitted, however concrete the provider arguments are.
func TestValidateWorkflowStepCuexTemplate_DoesNotExecuteProviders(t *testing.T) {
	t.Parallel()
	// Names a cluster unreachable from this process: were resolution running,
	// the read would fail or exit via GetConfigOrDie.
	concrete := `
import "vela/kube"

output: kube.#Read & {
	$params: {
		cluster: "some-remote-cluster"
		value: {
			apiVersion: "v1"
			kind:       "Secret"
			metadata: {
				name:      "does-not-exist"
				namespace: "does-not-exist"
			}
		}
	}
}`
	assert.NoError(t, ValidateWorkflowStepCuexTemplate(context.Background(), concrete))
}

// Pins the reason for two validators rather than one shared "superset"
// compiler. "vela/kube", "vela/http" and "vela/config" are registered by both
// but resolve to different packages with different $params schemas, and the
// wrong one does not error: the schema check silently vanishes. No bundled
// definition imports those paths, so only direct cases like these catch it.
func TestCuexTemplateValidators_AreNotInterchangeable(t *testing.T) {
	t.Parallel()

	// kube.#Get is workload-flavor; $params.resource belongs to it.
	workloadFlavor := `
import "vela/kube"

output: kube.#Get & {
	$params: {
		resource: {
			apiVersion: "v1"
			kind:       "ConfigMap"
		}
		totallyBogusField: "x"
	}
}`

	// kube.#Read is workflow-flavor; $params.value belongs to it.
	workflowFlavor := `
import "vela/kube"

output: kube.#Read & {
	$params: {
		value: {
			apiVersion: "v1"
			kind:       "ConfigMap"
		}
		totallyBogusField: "x"
	}
}`

	t.Run("component validator catches a bogus workload-flavor param", func(t *testing.T) {
		t.Parallel()
		err := ValidateCuexTemplate(context.Background(), workloadFlavor)
		assert.Error(t, err, "workload compiler must type-check its own $params schema")
		assert.Contains(t, err.Error(), "field not allowed")
	})

	t.Run("step validator catches a bogus workflow-flavor param", func(t *testing.T) {
		t.Parallel()
		err := ValidateWorkflowStepCuexTemplate(context.Background(), workflowFlavor)
		assert.Error(t, err, "workflow compiler must type-check its own $params schema")
		assert.Contains(t, err.Error(), "field not allowed")
	})

	// Pins the silent-loss hazard rather than desirable behaviour, so that
	// collapsing the validators back into one fails loudly here.
	t.Run("step validator does not catch a workload-flavor param", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, ValidateWorkflowStepCuexTemplate(context.Background(), workloadFlavor),
			"if this now errors, the flavors converged and the split may be revisitable")
	})

	// Component/Trait validation now runs with cue.Final() (see
	// validateCuexTemplateWith), which closes this one direction: kube.#Read
	// is not a field the workload flavor's vela/kube defines at all, so
	// forcing full concreteness surfaces it as "undefined field" instead of
	// silently passing. The step validator's side above is unaffected,
	// cue.Final() is not safe there, so the split is still justified.
	t.Run("component validator now catches an entirely wrong-flavor selector", func(t *testing.T) {
		t.Parallel()
		err := ValidateCuexTemplate(context.Background(), workflowFlavor)
		assert.Error(t, err, "if this now passes, cue.Final() stopped catching undefined selectors")
		assert.Contains(t, err.Error(), "undefined field")
	})
}

func stampedMeta(crate, apiVersion, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        naming.DefinitionName(crate, apiVersion, name),
		Labels:      naming.IdentityLabels(crate, apiVersion, name),
		Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)},
	}
}

func TestValidateDefinitionIdentity(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		meta       metav1.ObjectMeta
		crate      string
		apiVersion string
		wantErr    string
	}{
		"fully stamped": {meta: stampedMeta("s3", "v1", "bucket"), crate: "s3", apiVersion: "v1"},
		"legacy":        {meta: metav1.ObjectMeta{Name: "bucket"}},
		"legacy with only the name label": {
			meta: metav1.ObjectMeta{Name: "my-bucket", Labels: map[string]string{naming.LabelNameKey: "bucket"}},
		},
		"crateOnly":       {meta: stampedMeta("s3", "v1", "bucket"), crate: "s3", wantErr: "spec.crate is set but spec.apiVersion is empty"},
		"apiVersionOnly":  {meta: metav1.ObjectMeta{Name: "bucket"}, apiVersion: "v1", wantErr: "spec.apiVersion is set but spec.crate is empty"},
		"prereleaseValid": {meta: stampedMeta("s3", "v1beta2", "bucket"), crate: "s3", apiVersion: "v1beta2"},
		"crateHasUppercase": {
			crate:      "Widget-Kit",
			apiVersion: "v1",
			wantErr:    "spec.crate \"Widget-Kit\" is not a valid DNS-1123 label",
		},
		"crateHasSpace": {
			crate:      "widget kit",
			apiVersion: "v1",
			wantErr:    "spec.crate \"widget kit\" is not a valid DNS-1123 label",
		},
		"spec fields without the stamp": {
			meta: metav1.ObjectMeta{Name: "s3-v1-bucket"}, crate: "s3", apiVersion: "v1",
			wantErr: "crate-full-name is missing",
		},
		"a name the identity does not derive": {
			meta:  func() metav1.ObjectMeta { m := stampedMeta("s3", "v1", "bucket"); m.Name = "bucket"; return m }(),
			crate: "s3", apiVersion: "v1",
			wantErr: `metadata.name "bucket" must be "s3-v1-bucket"`,
		},
		"the stamp of another crate": {
			meta:  stampedMeta("a-v1-b", "v1", "c"),
			crate: "a", apiVersion: "v1",
			wantErr: `label definition.oam.dev/crate is "a-v1-b", must be "a"`,
		},
		"identity labels on a legacy definition": {
			meta:    metav1.ObjectMeta{Name: "bucket", Labels: map[string]string{naming.LabelCrateKey: "s3"}},
			wantErr: "label definition.oam.dev/crate is set but spec.crate is empty",
		},
		"full-name annotation on a legacy definition": {
			meta:    metav1.ObjectMeta{Name: "bucket", Annotations: map[string]string{naming.AnnoFullNameKey: "s3-v1-bucket"}},
			wantErr: "annotation definition.oam.dev/crate-full-name is set but spec.crate is empty",
		},
	}
	for caseName, cs := range cases {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			meta := cs.meta
			err := ValidateDefinitionIdentity(&meta, cs.crate, cs.apiVersion)
			if cs.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, cs.wantErr)
		})
	}
}

func TestDenyOnInvalidIdentity(t *testing.T) {
	logger := logging.New()
	stamped := stampedMeta("s3", "v1", "bucket")

	t.Run("consistent identity is not denied", func(t *testing.T) {
		resp, denied := DenyOnInvalidIdentity(logger, "ComponentDefinition", &stamped, "s3", "v1", types.UID("req-1"))
		assert.False(t, denied)
		assert.Equal(t, admission.Response{}, resp)
	})

	t.Run("inconsistent identity is denied, naming the kind and the requestUID", func(t *testing.T) {
		resp, denied := DenyOnInvalidIdentity(logger, "ComponentDefinition", &stamped, "s3", "", types.UID("req-2"))
		assert.True(t, denied)
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "spec.crate is set but spec.apiVersion is empty")
		assert.Contains(t, resp.Result.Message, "requestUID=req-2")
	})
}

// A policy's template is checked against the packages render offers it. A
// default-scope policy renders as a component. An Application-scoped policy
// in the system definition namespace gets cluster reads and guarded http; in
// any other namespace, reads confined to the Application's namespace, no
// network. No Application-scoped policy gets vela/helm, and none gets kube writes.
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
		"platform Application scope refuses vela/helm":   {v1beta1.ApplicationScope, "vela-system", "vela/helm", true},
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

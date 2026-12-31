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

package cuex

import (
	"context"
	"fmt"
	"testing"

	"cuelang.org/go/cue"
	cuev1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func TestPlatformPolicyPackageSetIsDeliberate(t *testing.T) {
	names := func(ps []interface{ GetName() string }) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.GetName())
		}
		return out
	}
	var platform, tenant []interface{ GetName() string }
	for _, p := range PlatformPolicyPackages() {
		platform = append(platform, p)
	}
	for _, p := range TenantPolicyPackages() {
		tenant = append(tenant, p)
	}
	require.ElementsMatch(t, []string{"addon", "crate", "base64", "cue", "util", "kube", "velaconfig", "config", "http", "helm"}, names(platform),
		"vela/helm only while --legacy-platform-policy-helm allows it")
	require.ElementsMatch(t, []string{"addon", "crate", "base64", "cue", "util", "kube", "velaconfig", "config"}, names(tenant),
		"no network and no Helm releases for policies outside the system definition namespace")
}

// vela/helm's #Render installs or upgrades a release, and an Application-scoped policy renders
// on every reconcile with nothing to track what it installs, so a tenant policy may not import
// it. The refusal says why, rather than CUE's "builtin package undefined".
func TestTenantPolicyHelmImportIsRefusedWithAReason(t *testing.T) {
	err := CheckTenantPolicyTemplate(`import "vela/helm"
_r: helm.#Render
out: 1
`)
	require.Error(t, err)
	require.ErrorContains(t, err, `"vela/helm"`)
	require.ErrorContains(t, err, "installs")
	v, err := ApplicationPolicyCompilerFor(context.Background(), "team-a").CompileString(context.Background(), `import "vela/helm"
out: helm.#Render
`)
	require.NoError(t, err)
	require.ErrorContains(t, v.Err(), `builtin package "vela/helm" undefined`, "the tenant policy compiler does not offer vela/helm")
}

// An Application-scoped policy in vela-system reads what the platform needs;
// one installed anywhere else reads its Application's namespace, and other
// namespaces only where they grant it, without any legacy flag.
func TestApplicationPolicyReads(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "team-a"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "vela-system"}, Data: map[string]string{"v": "platform"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "team-a"}, Data: map[string]string{"v": "mine"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Namespace: "shared"}, Data: map[string]string{"v": "shared"}},
	).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	read := func(policyNs, ns string) (string, error) {
		ctx := renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
			renderscope.DefinitionRef{Kind: "PolicyDefinition", Name: "p", Namespace: policyNs})
		v, err := ApplicationPolicyCompilerFor(ctx, policyNs).CompileString(ctx, `import "vela/kube"
_c: kube.#Get & {$params: resource: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "platform-config", namespace: "`+ns+`"}}}
out: _c.$returns.data.v
`)
		if err != nil {
			return "", err
		}
		return v.LookupPath(cue.ParsePath("out")).String()
	}
	got, err := read("vela-system", "vela-system")
	require.NoError(t, err)
	require.Equal(t, "platform", got, "a vela-system policy reads vela-system")

	got, err = read("team-a", "team-a")
	require.NoError(t, err)
	require.Equal(t, "mine", got, "a tenant policy reads its Application's namespace, with no legacy flag")
	got, err = read("team-a", "shared")
	require.NoError(t, err)
	require.Equal(t, "shared", got, "and a namespace that grants it")
	_, err = read("team-a", "vela-system")
	require.ErrorContains(t, err, renderscope.AnnotationReadableFrom, "but nowhere else")
}

func strutilPackage(t *testing.T, ns string) *unstructured.Unstructured {
	t.Helper()
	p := &cuev1alpha1.Package{
		TypeMeta:   metav1.TypeMeta{APIVersion: cuev1alpha1.GroupVersion.String(), Kind: "Package"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "strutil"},
		Spec: cuev1alpha1.PackageSpec{Path: "kit/strutil", Templates: map[string]string{
			"main.cue": "package strutil\n#Greet: {in: string, out: \"hello \" + in}\n"}},
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(p)
	require.NoError(t, err)
	return &unstructured.Unstructured{Object: raw}
}

const importsStrutil = `import "kit/strutil"
_g: strutil.#Greet & {in: "team"}
out: _g.out
`

// A PolicyDefinition in vela-system is platform code, and compiles with the
// Packages in vela-system as a ComponentDefinition does. It worked in 1.11.
func TestPlatformPolicyCompilerLoadsSystemPackages(t *testing.T) {
	prevLoad, prevWatch := cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler
	cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler = true, false
	t.Cleanup(func() {
		cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler = prevLoad, prevWatch
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{cuev1alpha1.PackageGroupVersionResource: "PackageList"},
		strutilPackage(t, "vela-system"))

	c := newPlatformPolicyCompiler(dyn)
	v, err := c.CompileString(context.Background(), importsStrutil)
	require.NoError(t, err)
	got, err := v.LookupPath(cue.ParsePath("out")).String()
	require.NoError(t, err)
	require.Equal(t, "hello team", got)
}

// Packages outside vela-system are not loaded into the platform policy
// compiler either: it follows the same rule as the workload compiler.
func TestPlatformPolicyCompilerIgnoresTenantPackages(t *testing.T) {
	prevLoad, prevWatch := cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler
	cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler = true, false
	t.Cleanup(func() {
		cuex.EnableExternalPackageForDefaultCompiler, cuex.EnableExternalPackageWatchForDefaultCompiler = prevLoad, prevWatch
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{cuev1alpha1.PackageGroupVersionResource: "PackageList"},
		strutilPackage(t, "team-a"))
	v, err := newPlatformPolicyCompiler(dyn).CompileString(context.Background(), importsStrutil)
	require.NoError(t, err)
	require.ErrorContains(t, v.Err(), `builtin package "kit/strutil" undefined`)
}

// A tenant Application-scoped policy gets no Packages (no network, and a
// Package can carry a provider). Importing one is refused with a reason, not
// with CUE's "builtin package undefined".
func TestTenantPolicyPackageImportIsRefusedWithAReason(t *testing.T) {
	ext, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: "strutil", Namespace: "vela-system"},
		Spec: cuev1alpha1.PackageSpec{Path: "kit/strutil", Templates: map[string]string{
			"main.cue": "package strutil\n#Greet: {in: string, out: \"hello \" + in}\n"}},
	})
	require.NoError(t, err)
	const id = "external://vela-system/strutil"
	for _, c := range []*cuex.Compiler{WorkloadCompiler.Get(), PlatformPolicyCompiler.Get()} {
		c.Externals.Set(id, ext)
	}
	t.Cleanup(func() {
		WorkloadCompiler.Get().Externals.Del(id)
		PlatformPolicyCompiler.Get().Externals.Del(id)
	})

	err = CheckTenantPolicyTemplate(importsStrutil)
	require.Error(t, err)
	require.ErrorContains(t, err, `"kit/strutil"`)
	require.ErrorContains(t, err, "Package vela-system/strutil")
	require.ErrorContains(t, err, "only to policies installed in vela-system")

	require.NoError(t, CheckTenantPolicyTemplate(`import "strings"
import "vela/kube"
out: strings.ToUpper("x")
_k: kube.#Get
`), "builtins and the CUE standard library are not Packages")
	require.NoError(t, CheckTenantPolicyTemplate(`import "other/unknown"
out: 1
`), "an import no Package provides is left to compilation to report")

	// The platform compiler compiles it.
	v, err := ApplicationPolicyCompilerFor(context.Background(), "vela-system").CompileString(context.Background(), importsStrutil)
	require.NoError(t, err)
	got, err := v.LookupPath(cue.ParsePath("out")).String()
	require.NoError(t, err)
	require.Equal(t, "hello team", got)
}

// No tenant Application-scoped policy may import vela/helm, and in the system definition
// namespace one is refused by default: a policy's render installs what #Render installs with
// nothing to track it.
func TestPolicyHelmImportIsRefusedEverywhere(t *testing.T) {
	require.Equal(t, legacy.Off, LegacyPlatformPolicyHelm, "off by default")
	const src = `import "vela/helm"
_r: helm.#Render
out: 1
`
	for name, check := range map[string]func(string) error{
		"platform": func(s string) error { return CheckPlatformPolicyTemplate(context.Background(), s) },
		"tenant":   CheckTenantPolicyTemplate,
		"render":   func(s string) error { return CheckPlatformPolicyHelm(context.Background(), s) },
	} {
		err := check(src)
		require.ErrorContains(t, err, `"vela/helm"`, name)
		require.ErrorContains(t, err, "helmchart component", name)
	}
	require.NoError(t, CheckPolicyImports(`import "vela/kube"
out: 1
`))
}

// A policy in the system definition namespace that imports vela/helm compiles under
// --legacy-platform-policy-helm=audit, and the use is reported; on admits it silently; off
// refuses it with the reason. A tenant policy is refused whatever the flag.
func TestPlatformPolicyHelmImportFollowsItsLegacyFlag(t *testing.T) {
	const src = `import "vela/helm"
_r: helm.#Render
out: 1
`
	prev := LegacyPlatformPolicyHelm
	t.Cleanup(func() { LegacyPlatformPolicyHelm = prev })

	LegacyPlatformPolicyHelm = legacy.Audit
	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagPlatformPolicyHelm))
	require.NoError(t, CheckPlatformPolicyHelm(context.Background(), src))
	require.NoError(t, CheckPlatformPolicyTemplate(context.Background(), src))
	require.Equal(t, before+2, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagPlatformPolicyHelm)), "each use is reported")
	require.Error(t, CheckTenantPolicyTemplate(src), "a tenant policy is refused whatever the flag")
	_, err := ApplicationPolicyCompilerFor(context.Background(), "vela-system").CompileString(context.Background(), `import "vela/helm"
out: helm.#Render
`)
	require.NotContains(t, fmt.Sprint(err), `builtin package "vela/helm" undefined`, "the platform policy compiler offers vela/helm")
	require.ErrorContains(t, err, "chart.source", "it reaches #Render, which wants a chart")

	LegacyPlatformPolicyHelm = legacy.On
	require.NoError(t, CheckPlatformPolicyHelm(context.Background(), src))
	require.NoError(t, CheckPlatformPolicyTemplate(context.Background(), src))
	require.Equal(t, before+2, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagPlatformPolicyHelm)), "silently")

	LegacyPlatformPolicyHelm = legacy.Off
	for name, check := range map[string]func(context.Context, string) error{
		"render": CheckPlatformPolicyHelm, "admission": CheckPlatformPolicyTemplate,
	} {
		err := check(context.Background(), src)
		require.ErrorContains(t, err, `"vela/helm"`, name)
		require.ErrorContains(t, err, "helmchart component", name)
		require.ErrorContains(t, err, "--legacy-platform-policy-helm", name)
	}
	require.NoError(t, CheckPlatformPolicyHelm(context.Background(), "import \"vela/kube\"\nout: 1\n"), "other imports are unaffected")
}

// Application-scoped policies read Configs wherever they are installed; writes stay refused.
func TestApplicationPoliciesMayReadConfigs(t *testing.T) {
	const reads = `import "vela/config"
_db: config.#Get & {$params: name: "db"}
`
	const writes = `import "vela/kube"
_w: kube.#Apply & {}
`
	for name, check := range map[string]func(string) error{
		"platform": func(s string) error { return CheckPlatformPolicyTemplate(context.Background(), s) },
		"tenant":   CheckTenantPolicyCalls,
	} {
		require.NoError(t, check(reads), name)
		require.ErrorContains(t, check(writes), "kube.#Apply", name)
		require.ErrorContains(t, check("import \"vela/config\"\n_c: config.#ImageRegistry & {}\n"), "config.#ImageRegistry", name)
	}
	require.NoError(t, CheckTenantPolicyTemplate(reads))
	require.ErrorContains(t, CheckTenantPolicyCalls(`import "vela/http"
`), "policy templates outside vela-system may not write or reach the network")
	require.ErrorContains(t, CheckWorkloadTemplate(reads), "vela/config", "a component, trait or default-scope policy may not")
}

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

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacmd "github.com/oam-dev/kubevela/pkg/cmd"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

func adoptTestMapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(appsv1.SchemeGroupVersion.WithKind("Deployment"), meta.RESTScopeNamespace)
	m.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	m.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	m.Add(corev1.SchemeGroupVersion.WithKind("Service"), meta.RESTScopeNamespace)
	m.Add(rbacv1.SchemeGroupVersion.WithKind("ClusterRole"), meta.RESTScopeRoot)
	return m
}

func helmAnnotations(name, ns string) map[string]string {
	return map[string]string{"meta.helm.sh/release-name": name, "meta.helm.sh/release-namespace": ns}
}

func adoptTestDeploy(ns, name string, replicas int32, annotations map[string]string, labels map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: annotations, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(replicas),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "live-image"}}},
			},
		},
	}
}

func adoptTestFactory(objs ...client.Object) velacmd.Factory {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(adoptTestMapper()).WithObjects(objs...).Build()
	return velacmd.NewDelegateFactory(func() (client.Client, error) { return cli, nil }, func() (*rest.Config, error) { return &rest.Config{}, nil })
}

func manifestDeploy(ns, name string) string {
	nsLine := ""
	if ns != "" {
		nsLine = "\n  namespace: " + ns
	}
	return fmt.Sprintf(`---
# Source: chart/templates/%s.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s%s
spec:
  replicas: 1
  template:
    spec:
      containers:
      - name: c
        image: manifest-image
`, name, name, nsLine)
}

func newHelmStore(t *testing.T, rels ...*release.Release) *storage.Storage {
	t.Helper()
	mem := driver.NewMemory()
	store := storage.Init(mem)
	for _, r := range rels {
		require.NoError(t, store.Create(r))
	}
	return store
}

func helmActionConfig(store *storage.Storage) *action.Configuration {
	return &action.Configuration{Releases: store}
}

func compileAdoptTemplate(t *testing.T) *AdoptOptions {
	t.Helper()
	v, err := cuex.CompileString(context.Background(), fmt.Sprintf("%s\n\n%s: %s", defaultAdoptTemplate, adoptCUETempVal, adoptCUETempFunc))
	require.NoError(t, err)
	return &AdoptOptions{AdoptTemplate: defaultAdoptTemplate, AdoptTemplateCUEValue: v}
}

func TestLoadHelmAdoptsOnlyLiveObjectsOwnedByTheRelease(t *testing.T) {
	const ns = "tenant"
	manifest := manifestDeploy("", "web") + manifestDeploy("", "ghost") + manifestDeploy("", "other") +
		manifestDeploy("kube-system", "coredns") + manifestDeploy("elsewhere", "xns") + `---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: web-role
`
	rel := &release.Release{Name: "rel", Namespace: ns, Version: 1, Manifest: manifest, Info: &release.Info{Status: release.StatusDeployed}}
	f := adoptTestFactory(
		adoptTestDeploy(ns, "web", 3, helmAnnotations("rel", ns), map[string]string{oam.LabelAppCluster: "prod"}),
		adoptTestDeploy(ns, "other", 1, helmAnnotations("another", ns), nil),
		adoptTestDeploy("kube-system", "coredns", 2, nil, nil),
		adoptTestDeploy("elsewhere", "xns", 1, helmAnnotations("rel", ns), nil),
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "web-role", Annotations: helmAnnotations("rel", ns)}},
	)

	errOut := &bytes.Buffer{}
	opt := compileAdoptTemplate(t)
	opt.Type, opt.Mode = adoptTypeHelm, adoptModeTakeOver
	opt.AppName, opt.AppNamespace = "rel", ns
	opt.HelmReleaseName, opt.HelmReleaseNamespace, opt.helmStorageNamespace = "rel", ns, ns
	opt.HelmConfig = helmActionConfig(newHelmStore(t, rel))
	opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: errOut}

	require.NoError(t, opt.loadHelm(context.Background(), f))

	got := map[string]int64{}
	for _, r := range opt.Resources {
		got[r.GetKind()+"/"+r.GetNamespace()+"/"+r.GetName()] = 1
		require.Equal(t, "local", r.GetLabels()[oam.LabelAppCluster], "cluster label must be reset to the queried cluster")
		if r.GetName() == "web" {
			replicas, _, _ := unstructured.NestedInt64(r.Object, "spec", "replicas")
			require.Equal(t, int64(3), replicas, "the live spec, not the release manifest, must be adopted")
		}
	}
	require.Equal(t, map[string]int64{"Deployment/tenant/web": 1, "ClusterRole//web-role": 1}, got)
	for _, skipped := range []string{"ghost", "other", "kube-system/coredns", "elsewhere/xns"} {
		require.Contains(t, errOut.String(), skipped)
	}

	// an operator can still opt in to objects in other namespaces that Helm itself labelled
	opt.Resources = nil
	opt.HelmAllowCrossNamespace = true
	require.NoError(t, opt.loadHelm(context.Background(), f))
	names := []string{}
	for _, r := range opt.Resources {
		names = append(names, r.GetNamespace()+"/"+r.GetName())
	}
	require.Contains(t, names, "elsewhere/xns")
	require.NotContains(t, names, "kube-system/coredns")

	app, err := opt.render()
	require.NoError(t, err)
	require.Equal(t, ns, app.Namespace)
}

func TestLoadHelmRefusesRecordClaimingAnotherNamespace(t *testing.T) {
	// The record lives in the tenant's namespace but claims to be a kube-system release.
	rel := &release.Release{Name: "rel", Namespace: "kube-system", Version: 1, Manifest: manifestDeploy("kube-system", "coredns"), Info: &release.Info{Status: release.StatusDeployed}}
	store := newHelmStore(t, rel)
	opt := compileAdoptTemplate(t)
	opt.Type, opt.Mode = adoptTypeHelm, adoptModeTakeOver
	opt.AppName, opt.AppNamespace = "rel", "tenant"
	opt.HelmReleaseName, opt.HelmReleaseNamespace, opt.helmStorageNamespace = "rel", "tenant", "tenant"
	opt.HelmConfig = helmActionConfig(store)
	opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
	err := opt.loadHelm(context.Background(), adoptTestFactory(adoptTestDeploy("kube-system", "coredns", 2, helmAnnotations("rel", "kube-system"), nil)))
	require.Error(t, err)
	require.Contains(t, err.Error(), "kube-system")
	require.Empty(t, opt.Resources)
}

func TestLoadHelmAllNamespacesNeedsStorageRecordInClaimedNamespace(t *testing.T) {
	rel := &release.Release{Name: "rel", Namespace: "kube-system", Version: 2, Manifest: manifestDeploy("", "coredns"), Info: &release.Info{Status: release.StatusDeployed}}
	live := adoptTestDeploy("kube-system", "coredns", 2, helmAnnotations("rel", "kube-system"), nil)
	newOpt := func() *AdoptOptions {
		opt := compileAdoptTemplate(t)
		opt.Type, opt.Mode, opt.HelmDriver = adoptTypeHelm, adoptModeTakeOver, "secret"
		opt.AppName = "rel"
		opt.HelmReleaseName = "rel"
		opt.HelmConfig = helmActionConfig(newHelmStore(t, rel))
		opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
		return opt
	}
	// No Helm storage Secret in kube-system: the record came from some other namespace.
	opt := newOpt()
	require.Error(t, opt.loadHelm(context.Background(), adoptTestFactory(live)))

	stored := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "sh.helm.release.v1.rel.v2",
		Labels: map[string]string{"owner": "helm", "name": "rel", "version": "2"}}, Type: "helm.sh/release.v1"}
	opt = newOpt()
	require.NoError(t, opt.loadHelm(context.Background(), adoptTestFactory(live, stored)))
	require.Equal(t, "kube-system", opt.AppNamespace)
	require.Len(t, opt.Resources, 1)
}

func TestMultipleRunResetsTenantClusterLabel(t *testing.T) {
	const ns = "tenant"
	deploy := adoptTestDeploy(ns, "web", 1, nil, map[string]string{oam.LabelAppCluster: "prod"})
	f := adoptTestFactory(deploy)
	prev := singleton.KubeClient.Get()
	singleton.KubeClient.Set(f.Client())
	singleton.RESTMapper.Set(adoptTestMapper())
	t.Cleanup(func() { singleton.KubeClient.Set(prev) })

	out := &bytes.Buffer{}
	opt := compileAdoptTemplate(t)
	opt.Type, opt.Mode, opt.All = adoptTypeNative, adoptModeTakeOver, true
	opt.AppNamespace = ns
	opt.ResourceTopologyRule = defaultResourceTopologyRule
	opt.AllGVKs = []schema.GroupVersionKind{appsv1.SchemeGroupVersion.WithKind("Deployment")}
	opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: out, ErrOut: out}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	require.NoError(t, opt.MultipleRun(f, cmd))
	require.Contains(t, out.String(), "apply-component:deployment-web")
	require.NotContains(t, out.String(), "prod")
}

func TestTakeOverApplyShowsTargetsAndAsksForConfirmation(t *testing.T) {
	const ns = "tenant"
	f := adoptTestFactory()
	newOpt := func(in io.Reader, errOut io.Writer, yes bool) *AdoptOptions {
		opt := compileAdoptTemplate(t)
		opt.Type, opt.Mode, opt.Apply, opt.Yes = adoptTypeNative, adoptModeTakeOver, true, yes
		opt.AppName, opt.AppNamespace = "web", ns
		local := adoptTestDeploy(ns, "web", 1, nil, map[string]string{oam.LabelAppCluster: "local"})
		remote := adoptTestDeploy("kube-system", "web", 1, nil, map[string]string{oam.LabelAppCluster: "prod"})
		for _, d := range []*appsv1.Deployment{local, remote} {
			m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(d)
			require.NoError(t, err)
			u := &unstructured.Unstructured{Object: m}
			u.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
			opt.Resources = append(opt.Resources, u)
		}
		opt.IOStreams = util.IOStreams{In: in, Out: &bytes.Buffer{}, ErrOut: errOut}
		return opt
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	restore := adoptStdinIsTerminal
	t.Cleanup(func() { adoptStdinIsTerminal = restore })

	// interactive, declined: summary shown, nothing applied
	adoptStdinIsTerminal = func(io.Reader) bool { return true }
	errOut := &bytes.Buffer{}
	require.NoError(t, newOpt(strings.NewReader("n\n"), errOut, false).Run(f, cmd))
	require.Contains(t, errOut.String(), "cluster prod, namespace kube-system")
	require.Contains(t, errOut.String(), "outside")
	apps := &v1beta1.ApplicationList{}
	require.NoError(t, f.Client().List(context.Background(), apps))
	require.Empty(t, apps.Items)

	// interactive, -y: no prompt, applied
	errOut.Reset()
	require.NoError(t, newOpt(strings.NewReader(""), errOut, true).Run(f, cmd))
	require.Contains(t, errOut.String(), "namespace kube-system")
	require.NoError(t, f.Client().List(context.Background(), apps))
	require.Len(t, apps.Items, 1)
}

// An object the manifest declares with generateName has no name to match a
// live object by, so it is reported and skipped rather than looked up.
func TestLoadHelmSkipsGenerateNameObjects(t *testing.T) {
	const ns = "tenant"
	manifest := manifestDeploy("", "web") + `---
apiVersion: v1
kind: ConfigMap
metadata:
  generateName: job-config-
`
	rel := &release.Release{Name: "rel", Namespace: ns, Version: 1, Manifest: manifest, Info: &release.Info{Status: release.StatusDeployed}}
	f := adoptTestFactory(
		adoptTestDeploy(ns, "web", 1, helmAnnotations("rel", ns), nil),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "job-config-abcde", Annotations: helmAnnotations("rel", ns)}},
	)
	errOut := &bytes.Buffer{}
	opt := compileAdoptTemplate(t)
	opt.Type, opt.Mode = adoptTypeHelm, adoptModeTakeOver
	opt.AppName, opt.AppNamespace = "rel", ns
	opt.HelmReleaseName, opt.HelmReleaseNamespace, opt.helmStorageNamespace = "rel", ns, ns
	opt.HelmConfig = helmActionConfig(newHelmStore(t, rel))
	opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: errOut}

	require.NoError(t, opt.loadHelm(context.Background(), f))
	require.Len(t, opt.Resources, 1)
	require.Equal(t, "web", opt.Resources[0].GetName())
	require.Contains(t, errOut.String(), "ConfigMap job-config-*")
	require.Contains(t, errOut.String(), "generateName")
}

// An object the manifest declares with neither name nor generateName is
// reported as nameless, not as a generateName object.
func TestLoadHelmSkipsNamelessObjects(t *testing.T) {
	const ns = "tenant"
	manifest := manifestDeploy("", "web") + `---
apiVersion: v1
kind: ConfigMap
metadata:
  labels: {a: b}
`
	rel := &release.Release{Name: "rel", Namespace: ns, Version: 1, Manifest: manifest, Info: &release.Info{Status: release.StatusDeployed}}
	f := adoptTestFactory(adoptTestDeploy(ns, "web", 1, helmAnnotations("rel", ns), nil))
	errOut := &bytes.Buffer{}
	opt := compileAdoptTemplate(t)
	opt.Type, opt.Mode = adoptTypeHelm, adoptModeTakeOver
	opt.AppName, opt.AppNamespace = "rel", ns
	opt.HelmReleaseName, opt.HelmReleaseNamespace, opt.helmStorageNamespace = "rel", ns, ns
	opt.HelmConfig = helmActionConfig(newHelmStore(t, rel))
	opt.IOStreams = util.IOStreams{In: &bytes.Buffer{}, Out: &bytes.Buffer{}, ErrOut: errOut}

	require.NoError(t, opt.loadHelm(context.Background(), f))
	require.Len(t, opt.Resources, 1)
	require.Contains(t, errOut.String(), "ConfigMap <no name>")
	require.Contains(t, errOut.String(), "no metadata.name")
	require.NotContains(t, errOut.String(), "generateName")
}

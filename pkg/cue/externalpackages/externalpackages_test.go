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

package externalpackages

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"cuelang.org/go/cue/build"
	"github.com/kubevela/pkg/apis/cue/v1alpha1"
	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/oam-dev/kubevela/pkg/legacy"
)

func pkgObj(t *testing.T, ns, name, path string) *unstructured.Unstructured {
	t.Helper()
	p := &v1alpha1.Package{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Package"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.PackageSpec{Path: path, Templates: map[string]string{"main": "package " + strings.ReplaceAll(name, "-", "") + "\n#Do: {}\n"},
			Provider: &v1alpha1.Provider{Protocol: v1alpha1.ProtocolHTTP, Endpoint: "http://127.0.0.1:1"}},
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(p)
	require.NoError(t, err)
	return &unstructured.Unstructured{Object: raw}
}

func fakeDynamic(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme,
		map[schema.GroupVersionResource]string{v1alpha1.PackageGroupVersionResource: "PackageList"}, objs...)
}

func externalNames(c *cuex.Compiler) []string {
	var names []string
	for _, p := range c.Externals.Values() {
		names = append(names, p.GetName())
	}
	sort.Strings(names)
	return names
}

// fakeInternal stands in for a built-in package such as vela/kube.
type fakeInternal struct{ name, path string }

func (f fakeInternal) GetName() string                             { return f.name }
func (f fakeInternal) GetPath() string                             { return f.path }
func (f fakeInternal) GetTemplates() []string                      { return nil }
func (f fakeInternal) GetImports() []*build.Instance               { return nil }
func (f fakeInternal) GetProviderFn(string) cuexruntime.ProviderFn { return nil }

func internalCompiler() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(fakeInternal{name: "kube", path: "vela/kube"})
}

// Packages go into compilers shared by every tenant, so only those in the system namespace are
// loaded. A Package elsewhere has no effect unless --legacy-namespaced-packages keeps the old
// behaviour.
func TestOnlySystemNamespacePackagesAreLoaded(t *testing.T) {
	dyn := fakeDynamic(
		pkgObj(t, "vela-system", "platform-ext", "ext/platform"),
		pkgObj(t, "team-a", "tenant-ext", "ext/tenant"),
	)
	defer func(m legacy.Mode) { LegacyNamespacedPackages = m }(LegacyNamespacedPackages)

	LegacyNamespacedPackages = legacy.Off
	c := internalCompiler()
	require.NoError(t, Load(context.Background(), c, dyn))
	require.Equal(t, []string{"platform-ext"}, externalNames(c))

	for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
		LegacyNamespacedPackages = mode
		c = internalCompiler()
		require.NoError(t, Load(context.Background(), c, dyn))
		require.Equal(t, []string{"platform-ext", "tenant-ext"}, externalNames(c), string(mode))
	}
}

// A Package named like a built-in provider would replace it (providers are keyed by name), and
// one under vela/ would shadow a built-in import path. Neither is loaded, from any namespace and
// in every mode. Two Packages with one name or path keep the system namespace's.
func TestPackagesCannotShadowBuiltinsOrEachOther(t *testing.T) {
	dyn := fakeDynamic(
		pkgObj(t, "vela-system", "kube", "ext/kube"),
		pkgObj(t, "vela-system", "my-kube", "vela/kube"),
		pkgObj(t, "vela-system", "other", "vela/other"),
		pkgObj(t, "vela-system", "dup", "ext/dup"),
		pkgObj(t, "team-a", "dup", "ext/dup2"),
		pkgObj(t, "team-a", "steal", "ext/dup"),
	)
	defer func(m legacy.Mode) { LegacyNamespacedPackages = m }(LegacyNamespacedPackages)
	LegacyNamespacedPackages = legacy.On
	c := internalCompiler()
	require.NoError(t, Load(context.Background(), c, dyn))
	require.Equal(t, []string{"dup"}, externalNames(c))
	for _, p := range c.Externals.Values() {
		require.Equal(t, "ext/dup", p.GetPath(), "the system namespace's dup is kept")
	}
}

// Every external provider call goes through the outbound guard: a loopback endpoint, or a
// redirect to one, is refused before dialling; replies are bounded.
func TestExternalProviderCallsAreGuarded(t *testing.T) {
	defer func(c *http.Client) { cuexruntime.DefaultClient.Set(c) }(cuexruntime.DefaultClient.Get())
	// Deny loopback the way an operator's deny ConfigMap would.
	_, loopback, err := net.ParseCIDR("127.0.0.0/8")
	require.NoError(t, err)
	httpguard.SetDenyFragment(httpguard.Policy{DenyCIDRs: []*net.IPNet{loopback}})
	defer httpguard.SetDenyFragment(httpguard.Policy{})
	GuardProviderClient()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/do", strings.NewReader("{}"))
	require.NoError(t, err)
	_, err = cuexruntime.DefaultClient.Get().Do(req)
	require.ErrorContains(t, err, "blocked SSRF target: 127.0.0.1", "loopback is refused by the outbound guard")

	client := cuexruntime.DefaultClient.Get()
	require.Equal(t, httpguard.MaxRequestTimeout, client.Timeout)
	require.NotNil(t, client.CheckRedirect)

	// Without the deny rule the same endpoint is reached, and the reply comes back.
	httpguard.SetDenyFragment(httpguard.Policy{})
	req, err = http.NewRequest(http.MethodPost, srv.URL+"/do", strings.NewReader("{}"))
	require.NoError(t, err)
	resp, err := cuexruntime.DefaultClient.Get().Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, `{"ok":true}`, string(body))
}

func TestProviderTLSIsVerifiedUnlessLegacy(t *testing.T) {
	defer func(c *http.Client, m legacy.Mode) {
		cuexruntime.DefaultClient.Set(c)
		LegacyPackageProviderInsecureTLS = m
	}(
		cuexruntime.DefaultClient.Get(), LegacyPackageProviderInsecureTLS)
	for mode, skip := range map[legacy.Mode]bool{legacy.Off: false, legacy.Audit: true, legacy.On: true} {
		LegacyPackageProviderInsecureTLS = mode
		GuardProviderClient()
		require.Equal(t, skip, insecureSkipVerify(cuexruntime.DefaultClient.Get()), string(mode))
	}
}

func TestBoundedBody(t *testing.T) {
	defer func(n int64) { httpguard.MaxResponseBytes = n }(httpguard.MaxResponseBytes)
	httpguard.MaxResponseBytes = 4
	b := &boundedBody{r: io.NopCloser(strings.NewReader("12345"))}
	_, err := io.ReadAll(b)
	require.ErrorContains(t, err, "larger than")
	b = &boundedBody{r: io.NopCloser(strings.NewReader("1234"))}
	got, err := io.ReadAll(b)
	require.NoError(t, err)
	require.Equal(t, "1234", string(got))
}

// Callers stop the informer by closing the compiler's StopCh, as they did
// with cuex's own ListenExternalPackages. A Listen that ignored it kept its
// watch open after a compiler Reload.
func TestListenStopsOnCompilerStopCh(t *testing.T) {
	c := internalCompiler()
	c.StopCh = make(chan struct{})
	done := make(chan struct{})
	go func() {
		Listen(c, fakeDynamic(), nil)
		close(done)
	}()
	close(c.StopCh)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Listen kept running after the compiler's StopCh was closed")
	}
}

// The watch keeps Load's order whatever order events arrive in: a system namespace Package
// takes its name and path from a tenant Package let in by the legacy flag, and a Package
// refused for a clash is loaded once the clash is gone.
func TestListenKeepsTheSystemNamespaceFirst(t *testing.T) {
	defer func(m legacy.Mode) { LegacyNamespacedPackages = m }(LegacyNamespacedPackages)
	LegacyNamespacedPackages = legacy.On
	gvr := v1alpha1.PackageGroupVersionResource
	dyn := fakeDynamic(pkgObj(t, "team-a", "shared", "ext/shared"))
	c := internalCompiler()
	c.StopCh = make(chan struct{})
	listening := make(chan struct{})
	go func() {
		defer close(listening)
		Listen(c, dyn, nil)
	}()
	// Stopped and waited for before the deferred restore of the flag Listen reads.
	defer func() {
		close(c.StopCh)
		<-listening
	}()
	loaded := func(want ...string) func() bool {
		return func() bool {
			got := append([]string(nil), c.Externals.Keys()...)
			sort.Strings(got)
			sort.Strings(want)
			return strings.Join(got, ",") == strings.Join(want, ",")
		}
	}
	require.Eventually(t, loaded("external://team-a/shared"), 5*time.Second, 20*time.Millisecond)

	_, err := dyn.Resource(gvr).Namespace("vela-system").Create(context.Background(), pkgObj(t, "vela-system", "shared", "ext/shared"), metav1.CreateOptions{})
	require.NoError(t, err)
	require.Eventually(t, loaded("external://vela-system/shared"), 5*time.Second, 20*time.Millisecond,
		"the platform's Package takes the name from the tenant's")

	require.NoError(t, dyn.Resource(gvr).Namespace("vela-system").Delete(context.Background(), "shared", metav1.DeleteOptions{}))
	require.Eventually(t, loaded("external://team-a/shared"), 5*time.Second, 20*time.Millisecond,
		"the tenant's Package is loaded once the clash is gone")
}

// A resync replaces Packages in place: a render that imports one while the watch resyncs never
// finds it missing.
func TestAResyncNeverDropsALoadedPackage(t *testing.T) {
	defer func(m legacy.Mode) { LegacyNamespacedPackages = m }(LegacyNamespacedPackages)
	LegacyNamespacedPackages = legacy.Off
	c := internalCompiler()
	objs := []interface{}{pkgObj(t, "vela-system", "platform-ext", "ext/platform")}
	resync(c, objs)
	id := "external://vela-system/platform-ext"
	_, ok := c.Externals.Get(id)
	require.True(t, ok)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				resync(c, objs)
			}
		}
	}()
	missing := 0
	for i := 0; i < 200000; i++ {
		if _, ok := c.Externals.Get(id); !ok {
			missing++
		}
	}
	close(stop)
	<-done
	require.Zero(t, missing, "the Package was missing during a resync")
}

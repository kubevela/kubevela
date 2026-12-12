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

// Package externalpackages loads CueX Package objects into vela-core's compilers, and guards the
// calls their providers make.
//
// The compilers are shared by every tenant, so a Package is a controller extension: what it
// registers changes how every namespace's templates resolve, and its provider endpoint is
// called by vela-core. Only Packages in the system definition namespace are loaded, unless
// --legacy-namespaced-packages keeps the old behaviour. Whatever the mode, a Package cannot
// take a built-in provider's name, an import path under vela/, or another Package's name or
// path. Every provider call goes through the outbound HTTP guard.
package externalpackages

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/kubevela/pkg/apis/cue/v1alpha1"
	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/singleton"
	workflowfeatures "github.com/kubevela/workflow/pkg/features"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	kcache "k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var (
	// LegacyNamespacedPackages is --legacy-namespaced-packages: whether Packages outside the
	// system definition namespace are still loaded.
	LegacyNamespacedPackages = legacy.Audit
	// LegacyPackageProviderInsecureTLS is --legacy-package-provider-insecure-tls: whether
	// external provider calls still skip TLS verification.
	LegacyPackageProviderInsecureTLS = legacy.Audit
)

const (
	flagNamespacedPackages = "namespaced-packages"
	flagInsecureTLS        = "package-provider-insecure-tls"
	maxRedirects           = 10
	builtinPathPrefix      = "vela/"
)

// Load lists the Packages the current mode allows and registers them in c. dyn may be nil for
// the process-wide dynamic client.
func Load(ctx context.Context, c *cuex.Compiler, dyn dynamic.Interface) error {
	if dyn == nil {
		dyn = singleton.DynamicClient.Get()
	}
	res := dyn.Resource(v1alpha1.PackageGroupVersionResource)
	var list *unstructured.UnstructuredList
	var err error
	if LegacyNamespacedPackages.Allows() {
		list, err = res.List(ctx, metav1.ListOptions{})
	} else {
		list, err = res.Namespace(oam.SystemDefinitionNamespace).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return err
	}
	pkgs := make([]*v1alpha1.Package, 0, len(list.Items))
	for i := range list.Items {
		p := &v1alpha1.Package{}
		if err := apiruntime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, p); err != nil {
			return err
		}
		pkgs = append(pkgs, p)
	}
	sortPackages(pkgs)
	for _, p := range pkgs {
		register(ctx, c, p)
	}
	return nil
}

// sortPackages puts the system namespace's Packages first, then orders by namespace/name, so a
// tenant Package let in by the legacy flag can never take a name or path the platform's use.
func sortPackages(pkgs []*v1alpha1.Package) {
	sort.SliceStable(pkgs, func(i, j int) bool {
		si, sj := pkgs[i].Namespace == oam.SystemDefinitionNamespace, pkgs[j].Namespace == oam.SystemDefinitionNamespace
		if si != sj {
			return si
		}
		return pkgs[i].Namespace+"/"+pkgs[i].Name < pkgs[j].Namespace+"/"+pkgs[j].Name
	})
}

// resync registers every watched Package again in Load's order, whatever order events arrived
// in: a Package added later can take a name or path from one ordered after it, and one refused
// for a clash is loaded once the clash is gone. The new set is decided first and then written
// over the old in place, so a Package that stays is never missing from c. Packages are few and
// change rarely.
func resync(c *cuex.Compiler, objs []interface{}) {
	var pkgs []*v1alpha1.Package
	for _, o := range objs {
		if p, ok := asPackage(o); ok {
			pkgs = append(pkgs, p)
		}
	}
	sortPackages(pkgs)
	ctx := context.Background()
	keep := map[string]cuexruntime.Package{}
	var order []string
	for _, p := range pkgs {
		id := externalID(p)
		if !allowedNamespace(ctx, p) {
			continue
		}
		if err := admissibleAmong(c, p, id, keep); err != nil {
			klog.ErrorS(err, "Refused to load a Package", "package", klog.KObj(p))
			continue
		}
		ext, err := cuexruntime.NewExternalPackage(p)
		if err != nil {
			klog.ErrorS(err, "Failed to parse a Package", "package", klog.KObj(p))
			continue
		}
		keep[id] = ext
		order = append(order, id)
	}
	for _, k := range c.Externals.Keys() {
		if _, ok := keep[k]; strings.HasPrefix(k, externalPrefix) && !ok {
			c.Externals.Del(k)
		}
	}
	for _, id := range order {
		c.Externals.Set(id, keep[id])
	}
}

// Listen keeps c's Packages in step with the cluster until stop is closed.
// A nil stop falls back to c.StopCh, as cuex's own ListenExternalPackages
// did, so callers that close c.StopCh on reload still stop the informer; with
// neither set it runs forever. dyn may be nil for the process-wide dynamic client.
func Listen(c *cuex.Compiler, dyn dynamic.Interface, stop <-chan struct{}) {
	if dyn == nil {
		dyn = singleton.DynamicClient.Get()
	}
	if stop == nil {
		stop = c.StopCh
	}
	if stop == nil {
		stop = make(chan struct{})
	}
	ns := oam.SystemDefinitionNamespace
	if LegacyNamespacedPackages.Allows() {
		ns = metav1.NamespaceAll
	}
	factory := dynamicinformer.NewFilteredDynamicSharedInformerFactory(dyn, c.ResyncPeriod, ns, nil)
	informer := factory.ForResource(v1alpha1.PackageGroupVersionResource).Informer()
	store := informer.GetStore()
	sync := func() { resync(c, store.List()) }
	_, _ = informer.AddEventHandler(kcache.ResourceEventHandlerFuncs{
		AddFunc:    func(interface{}) { sync() },
		UpdateFunc: func(_, _ interface{}) { sync() },
		DeleteFunc: func(interface{}) { sync() },
	})
	informer.Run(stop)
}

func asPackage(obj interface{}) (*v1alpha1.Package, bool) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, false
	}
	p := &v1alpha1.Package{}
	if err := apiruntime.DefaultUnstructuredConverter.FromUnstructured(u.Object, p); err != nil {
		return nil, false
	}
	return p, true
}

// externalID is the key the upstream package manager uses for a Package.
func externalID(p *v1alpha1.Package) string {
	return externalPrefix + p.Namespace + "/" + p.Name
}

// externalPrefix starts the key of every Package this package registers.
const externalPrefix = "external://"

// register adds p to c if the mode and the naming rules allow it.
func register(ctx context.Context, c *cuex.Compiler, p *v1alpha1.Package) {
	id := externalID(p)
	if !allowedNamespace(ctx, p) {
		c.Externals.Del(id)
		return
	}
	if err := admissible(c, p, id); err != nil {
		klog.ErrorS(err, "Refused to load a Package", "package", klog.KObj(p))
		c.Externals.Del(id)
		return
	}
	ext, err := cuexruntime.NewExternalPackage(p)
	if err != nil {
		klog.ErrorS(err, "Failed to parse a Package", "package", klog.KObj(p))
		return
	}
	c.Externals.Set(id, ext)
}

// allowedNamespace reports whether p's namespace may load into the shared compilers: the system
// namespace, or any under --legacy-namespaced-packages.
func allowedNamespace(ctx context.Context, p *v1alpha1.Package) bool {
	if p.Namespace == oam.SystemDefinitionNamespace {
		return true
	}
	if err := LegacyNamespacedPackages.Check(ctx, nil, p, flagNamespacedPackages,
		fmt.Sprintf("Package %s/%s is outside %s and is not loaded into the shared CUE compilers", p.Namespace, p.Name, oam.SystemDefinitionNamespace)); err != nil {
		klog.InfoS("Ignored a Package outside the system namespace", "package", klog.KObj(p), "reason", err.Error())
		return false
	}
	return true
}

// admissibleAmong is admissible against the Packages in others rather than those c holds.
func admissibleAmong(c *cuex.Compiler, p *v1alpha1.Package, id string, others map[string]cuexruntime.Package) error {
	if err := admissibleBuiltin(c, p); err != nil {
		return err
	}
	return admissibleExternal(p, id, others)
}

// admissible refuses a Package that would shadow a built-in package or another Package:
// providers are looked up by name and imports by path, so either would change what a template
// it never named resolves to.
func admissible(c *cuex.Compiler, p *v1alpha1.Package, id string) error {
	if err := admissibleBuiltin(c, p); err != nil {
		return err
	}
	others := map[string]cuexruntime.Package{}
	for _, key := range c.Externals.Keys() {
		if other, ok := c.Externals.Get(key); ok {
			others[key] = other
		}
	}
	return admissibleExternal(p, id, others)
}

func admissibleBuiltin(c *cuex.Compiler, p *v1alpha1.Package) error {
	if strings.HasPrefix(p.Spec.Path, builtinPathPrefix) {
		return fmt.Errorf("import path %q is under %s, which is reserved for built-in packages", p.Spec.Path, builtinPathPrefix)
	}
	for _, b := range c.Internals.Values() {
		if b.GetName() == p.Name {
			return fmt.Errorf("name %q is a built-in provider's", p.Name)
		}
		if b.GetPath() == p.Spec.Path {
			return fmt.Errorf("import path %q is a built-in package's", p.Spec.Path)
		}
	}
	return nil
}

func admissibleExternal(p *v1alpha1.Package, id string, others map[string]cuexruntime.Package) error {
	keys := make([]string, 0, len(others))
	for key := range others {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key == id {
			continue
		}
		other := others[key]
		if other.GetName() == p.Name {
			return fmt.Errorf("name %q is already used by Package %s", p.Name, strings.TrimPrefix(key, "external://"))
		}
		if other.GetPath() == p.Spec.Path {
			return fmt.Errorf("import path %q is already used by Package %s", p.Spec.Path, strings.TrimPrefix(key, "external://"))
		}
	}
	return nil
}

// GuardProviderClient replaces the client every external provider call is made with by one
// held to the outbound HTTP policy that vela/http calls are: the host checked before dialling,
// each dialled address checked, each redirect hop checked, a timeout, and a bounded reply. The
// policy is read for each call, so a reloaded deny list applies at once. TLS is verified unless
// --legacy-package-provider-insecure-tls keeps the old behaviour.
func GuardProviderClient() {
	insecure := LegacyPackageProviderInsecureTLS.Allows()
	cuexruntime.DefaultClient.Set(&http.Client{
		Transport: &guardedTransport{insecure: insecure},
		Timeout:   httpguard.MaxRequestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			return requestPolicy().BlockedHost(req.URL.Host)
		},
	})
}

// requestPolicy is the outbound policy for one call, as vela/http builds it.
func requestPolicy() httpguard.Policy {
	policy := httpguard.Current()
	if utilfeature.DefaultMutableFeatureGate.Enabled(workflowfeatures.BlockPrivateHTTPAddresses) {
		policy.BlockPrivate = true
	}
	return policy
}

// guardedTransport makes each call through a transport built for the current policy, checks
// the host before dialling, and bounds the reply. The upstream provider reads the whole body,
// so the bound has to be on the body it is handed.
type guardedTransport struct {
	insecure bool
}

func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	policy := requestPolicy()
	if err := policy.BlockedHost(req.URL.Host); err != nil {
		return nil, err
	}
	if t.insecure && req.URL.Scheme == "https" {
		_ = LegacyPackageProviderInsecureTLS.Check(req.Context(), nil, nil, flagInsecureTLS,
			fmt.Sprintf("external provider %s called without verifying its TLS certificate", req.URL.Host))
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{InsecureSkipVerify: t.insecure} //nolint:gosec // only when the legacy flag asks for it
	transport := httpguard.SecureTransport(base, policy)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	resp.Body = &boundedBody{r: resp.Body, done: transport.CloseIdleConnections}
	return resp, nil
}

// boundedBody fails a read once more than httpguard.MaxResponseBytes have been read.
type boundedBody struct {
	r    io.ReadCloser
	n    int64
	done func()
}

func (b *boundedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.n > httpguard.MaxResponseBytes {
		return n, fmt.Errorf("external provider reply is larger than %d bytes", httpguard.MaxResponseBytes)
	}
	return n, err
}

// Close closes the body and releases the per-call transport's connections.
func (b *boundedBody) Close() error {
	err := b.r.Close()
	if b.done != nil {
		b.done()
	}
	return err
}

// insecureSkipVerify reports whether a client GuardProviderClient built skips TLS verification.
func insecureSkipVerify(c *http.Client) bool {
	g, ok := c.Transport.(*guardedTransport)
	return ok && g.insecure
}

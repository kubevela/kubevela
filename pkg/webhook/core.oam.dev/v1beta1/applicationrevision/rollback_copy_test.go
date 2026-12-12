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

package applicationrevision

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/util/compression"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgcache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/legacy"
	apputil "github.com/oam-dev/kubevela/pkg/utils/app"
)

const (
	ns      = "team-a"
	refused = "only the KubeVela controller may write what a revision renders from"
)

// startEnv starts an API server with the KubeVela CRDs, without webhooks, and a namespace ns.
func startEnv(t *testing.T) (*rest.Config, client.WithWatch) {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "..", "..", "charts", "vela-core", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, env.Stop()) })
	cli, err := client.NewWithWatch(cfg, client.Options{Scheme: envScheme(t)})
	require.NoError(t, err)
	require.NoError(t, cli.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	return cfg, cli
}

func envScheme(t *testing.T) *runtime.Scheme {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, v1beta1.AddToScheme(scheme))
	return scheme
}

// userCreate creates obj as the API server stores it, then asks h whether a user may create
// that object, as the webhook is asked after the API server has decoded and pruned the request.
// A refused object is removed again.
func userCreate(ctx context.Context, h *ValidatingHandler, c client.Client, obj client.Object, opts ...client.CreateOption) error {
	if err := c.Create(ctx, obj, opts...); err != nil {
		return err
	}
	stored := &unstructured.Unstructured{}
	stored.SetGroupVersionKind(v1beta1.ApplicationRevisionGroupVersionKind)
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), stored); err != nil {
		return err
	}
	raw, err := json.Marshal(stored.Object)
	if err != nil {
		return err
	}
	resp := h.Handle(ctx, admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create, UserInfo: authenticationv1.UserInfo{Username: "kubernetes-admin"},
		Object: runtime.RawExtension{Raw: raw},
	}})
	if !resp.Allowed {
		_ = c.Delete(ctx, obj)
		return errors.New(resp.Result.Message)
	}
	return nil
}

// The controller stores a revision compressed (featureGates.zstdApplicationRevision, on by
// default), with the Application and definitions it rendered from as it read them, server
// populated metadata (uid, resourceVersion, managedFields...) included. vela up --revision
// copies such a revision compressed again; a client that copies it uncompressed has the copy's
// embedded metadata pruned to the CRD schema by the API server before the webhook sees it.
// Either copy renders exactly what the controller rendered, so it is admitted; a copy that
// changes what it renders is not.
func TestARollbackCopyOfACompressedControllerRevisionIsAdmitted(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	LegacyRevisionWrites, RevisionWriters = legacy.Off, nil

	_, cli := startEnv(t)
	ctx := context.Background()

	// What the controller renders from, read back from the API server as the controller reads it.
	def := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: ns, Labels: map[string]string{"team": "a"}},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload:  common.WorkloadTypeDescriptor{Type: "autodetects.core.oam.dev"},
			Schematic: &common.Schematic{CUE: &common.CUE{Template: `output: {apiVersion: "v1", kind: "ConfigMap"}`}},
		},
	}
	require.NoError(t, cli.Create(ctx, def))
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns, Annotations: map[string]string{"note": "x"}},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
			Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(`{"image":"nginx"}`)},
		}}},
	}
	require.NoError(t, cli.Create(ctx, app))
	require.NotEmpty(t, app.UID)
	require.NotEmpty(t, def.ManagedFields, "the definition carries server populated metadata")

	// The controller's revision, compressed as the controller writes it.
	genuine := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{
		Name: "shop-v1", Namespace: ns, Labels: map[string]string{"app.oam.dev/name": "shop"},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(app, v1beta1.ApplicationKindVersionKind)},
	}}
	genuine.Spec.Application = *app.DeepCopy()
	genuine.Spec.Application.Status = common.AppStatus{}
	genuine.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{"webservice": def.DeepCopy()}
	// A ref-objects component's object, recorded as the controller read it.
	referred := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: ns, Labels: map[string]string{"team": "a"}},
		Data: map[string]string{"k": "v"}}
	require.NoError(t, cli.Create(ctx, referred))
	referred.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
	require.NotEmpty(t, referred.ManagedFields, "the referred object carries server populated metadata")
	referredRaw, err := json.Marshal(referred)
	require.NoError(t, err)
	genuine.Spec.ReferredObjects = []common.ReferredObject{{RawExtension: runtime.RawExtension{Raw: referredRaw}}}
	genuine.Spec.Compression.SetType(compression.Zstd)
	require.NoError(t, cli.Create(ctx, genuine))
	// The Application has moved on from shop-v1, so the rollback is numbered after it.
	app.Status.LatestRevision = &common.Revision{Name: "shop-v2", Revision: 2}
	require.NoError(t, cli.Status().Update(ctx, app))

	h := handler()
	h.Reader = cli
	admit := func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		return userCreate(ctx, h, c, obj, opts...)
	}
	userCli := interceptor.NewClient(cli, interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if obj.GetObjectKind().GroupVersionKind() == v1beta1.ApplicationRevisionGroupVersionKind {
			return admit(ctx, c, obj, opts...)
		}
		return c.Create(ctx, obj, opts...)
	}})

	// vela up shop --revision shop-v1 --publish-version v1.0
	rev, _, err := apputil.RollbackApplicationWithRevision(ctx, userCli, "shop", ns, "shop-v1", "v1.0")
	require.NoError(t, err, "a rollback copy of the controller's compressed revision")
	require.Equal(t, "shop-v3", rev.Name)

	// A copy that changes what it renders is refused, however it is made.
	copyOf := func(name string, mutate func(*v1beta1.ApplicationRevision)) *v1beta1.ApplicationRevision {
		r := &v1beta1.ApplicationRevision{}
		require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(genuine), r))
		r.ObjectMeta = metav1.ObjectMeta{Name: name, Namespace: ns, Labels: r.Labels, OwnerReferences: r.OwnerReferences}
		r.Spec.Compression.SetType(compression.Uncompressed)
		mutate(r)
		return r
	}
	for name, mutate := range map[string]func(*v1beta1.ApplicationRevision){
		"a definition's template": func(r *v1beta1.ApplicationRevision) {
			r.Spec.ComponentDefinitions["webservice"].Spec.Schematic.CUE.Template = `output: {apiVersion: "v1", kind: "Secret"}`
		},
		"a definition's labels": func(r *v1beta1.ApplicationRevision) {
			r.Spec.ComponentDefinitions["webservice"].Labels["team"] = "b"
		},
		"the application's spec": func(r *v1beta1.ApplicationRevision) {
			r.Spec.Application.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"image":"evil"}`)}
		},
		"the application's annotations": func(r *v1beta1.ApplicationRevision) {
			r.Spec.Application.Annotations["note"] = "y"
		},
		"an added definition": func(r *v1beta1.ApplicationRevision) {
			extra := r.Spec.ComponentDefinitions["webservice"].DeepCopy()
			extra.Name = "worker"
			r.Spec.ComponentDefinitions["worker"] = extra
		},
		"a referred object": func(r *v1beta1.ApplicationRevision) {
			r.Spec.ReferredObjects[0].Raw = []byte(strings.Replace(string(r.Spec.ReferredObjects[0].Raw), `"k":"v"`, `"k":"evil"`, 1))
		},
	} {
		require.ErrorContains(t, admit(ctx, cli, copyOf("shop-v8", mutate)), refused, "a copy that changes %s", name)
	}
	require.NoError(t, admit(ctx, cli, copyOf("shop-v9", func(*v1beta1.ApplicationRevision) {})), "an unchanged uncompressed copy")

	// A compressed copy is not pruned, so it must be the stored payload itself.
	forged := copyOf("shop-v10", func(r *v1beta1.ApplicationRevision) {
		r.Spec.Compression.SetType(compression.Zstd)
		r.Spec.Application.UID = "forged"
	})
	require.ErrorContains(t, admit(ctx, cli, forged), refused, "a compressed copy whose embedded metadata is not the controller's")
	stored := &v1beta1.ApplicationRevision{}
	require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(genuine), stored))
	stripped := copyOf("shop-v12", func(r *v1beta1.ApplicationRevision) {
		r.Spec = asServerPrunes(stored.Spec)
		r.Spec.Compression.SetType(compression.Zstd)
	})
	require.ErrorContains(t, admit(ctx, cli, stripped), refused, "a compressed copy with the embedded metadata cut as the API server prunes it")
	require.NoError(t, admit(ctx, cli, copyOf("shop-v11", func(r *v1beta1.ApplicationRevision) {
		r.Spec.Compression.SetType(compression.Zstd)
	})), "a compressed copy of the stored payload")
}

// With sharding, vela-core's cache holds only the revisions of its own shard, while the webhook
// (served by the master shard) admits copies of every shard's revisions. A rollback copy of a
// revision another shard's controller made is admitted.
func TestARollbackCopyOfAnotherShardsRevisionIsAdmitted(t *testing.T) {
	defer func(m legacy.Mode, w []string) { LegacyRevisionWrites, RevisionWriters = m, w }(LegacyRevisionWrites, RevisionWriters)
	LegacyRevisionWrites, RevisionWriters = legacy.Off, nil
	defer func(e bool, id string) { sharding.EnableSharding, sharding.ShardID = e, id }(sharding.EnableSharding, sharding.ShardID)
	sharding.EnableSharding, sharding.ShardID = true, sharding.MasterShardID

	cfg, cli := startEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := envScheme(t)
	// The manager as vela-core builds it (cmd/core/app/server.go).
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		NewCache: pkgcache.BuildCache(ctx, ctrlcache.Options{Scheme: scheme},
			&v1beta1.Application{}, &v1beta1.ApplicationRevision{}, &v1beta1.ResourceTracker{}),
	})
	require.NoError(t, err)
	h := newValidatingHandler(mgr)
	h.controllerUser = controllerSA
	started := make(chan error, 1)
	go func() { started <- mgr.Start(ctx) }()
	syncCtx, syncCancel := context.WithTimeout(ctx, time.Minute)
	defer syncCancel()
	if !mgr.GetCache().WaitForCacheSync(syncCtx) {
		select {
		case err := <-started:
			t.Fatalf("the manager did not start: %v", err)
		default:
			t.Fatal("the manager's cache did not sync")
		}
	}

	// A revision shard-0's controller made for its Application.
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns, Labels: map[string]string{sharding.LabelKubeVelaScheduledShardID: "shard-0"}},
		Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
	}
	require.NoError(t, cli.Create(ctx, app))
	genuine := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{
		Name: "shop-v1", Namespace: ns,
		Labels:          map[string]string{"app.oam.dev/name": "shop", sharding.LabelKubeVelaScheduledShardID: "shard-0"},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(app, v1beta1.ApplicationKindVersionKind)},
	}}
	genuine.Spec.Application = *app.DeepCopy()
	genuine.Spec.Compression.SetType(compression.Zstd)
	require.NoError(t, cli.Create(ctx, genuine))

	cp := &v1beta1.ApplicationRevision{}
	require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(genuine), cp))
	cp.ObjectMeta = metav1.ObjectMeta{Name: "shop-v2", Namespace: ns, Labels: cp.Labels, OwnerReferences: cp.OwnerReferences}
	require.NoError(t, userCreate(ctx, h, cli, cp), "a copy of a revision of another shard")

	edited := cp.DeepCopy()
	edited.ObjectMeta = metav1.ObjectMeta{Name: "shop-v3", Namespace: ns, Labels: cp.Labels, OwnerReferences: cp.OwnerReferences}
	edited.Spec.Application.Spec.Components[0].Type = "worker"
	require.ErrorContains(t, userCreate(ctx, h, cli, edited), refused, "an edited copy of a revision of another shard")
}

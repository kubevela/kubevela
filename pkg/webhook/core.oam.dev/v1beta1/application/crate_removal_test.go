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

package application

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const removalController = "system:serviceaccount:vela-system:kubevela-vela-core"

// removalCluster is a user Application platform installing addon storage,
// whose crate aws-s3 installs aws-s3/v1/bucket, which shop uses when used.
func removalCluster(t *testing.T, used bool, extra ...client.Object) (*ValidatingHandler, *v1beta1.Application, *v1beta1.Application, *v1beta1.Application) {
	t.Helper()
	user := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "platform", Namespace: "team-a"}}
	addonApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-storage", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonName: "storage", oam.LabelAppName: "platform", oam.LabelAppNamespace: "team-a"}}}
	crateApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "crate-aws-s3", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{velatypes.LabelDefinitionCrate: "aws-s3", oam.LabelAddonName: "storage",
			oam.LabelAppName: "addon-storage", oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS}}}
	objs := []client.Object{user, addonApp, crateApp, appliedBucket(t),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: velatypes.DefaultKubeVelaNS}}}
	if used {
		objs = append(objs, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "c", Type: "aws-s3/v1/bucket"}}}})
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, extra...)...).Build()
	h := &ValidatingHandler{Client: cli, Live: cli, Decoder: admission.NewDecoder(scheme), controllerUsername: removalController}
	return h, user, addonApp, crateApp
}

// appliedBucket is aws-s3/v1/bucket as crate-aws-s3 applied it.
func appliedBucket(t *testing.T) client.Object {
	t.Helper()
	bucket := map[string]interface{}{"apiVersion": "core.oam.dev/v1beta1", "kind": v1beta1.ComponentDefinitionKind,
		"metadata": map[string]interface{}{"name": "bucket"}, "spec": map[string]interface{}{"workload": map[string]interface{}{"type": "autodetects.core.oam.dev"}}}
	app, err := cratesvc.RenderApplication(&crate.Crate{Name: "aws-s3", Version: "1.0.0",
		Lines: map[string]crate.Line{"v1": {APIVersion: "v1", Enabled: true, Definitions: []map[string]interface{}{bucket}}}}, "", nil)
	require.NoError(t, err)
	for _, c := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		c := c.(map[string]interface{})
		if c["name"] != "aws-s3-v1-defs" {
			continue
		}
		def := &unstructured.Unstructured{Object: c["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})}
		labels := def.GetLabels()
		labels[oam.LabelAppName], labels[oam.LabelAppNamespace] = "crate-aws-s3", velatypes.DefaultKubeVelaNS
		def.SetLabels(labels)
		return def
	}
	t.Fatal("no aws-s3-v1-defs")
	return nil
}

func deleteRequest(t *testing.T, app *v1beta1.Application, user string) admission.Request {
	t.Helper()
	raw, err := json.Marshal(app)
	require.NoError(t, err)
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Delete, Namespace: app.Namespace, Name: app.Name,
		Resource:  metav1.GroupVersionResource{Group: "core.oam.dev", Version: "v1beta1", Resource: "applications"},
		OldObject: runtime.RawExtension{Raw: raw}, UserInfo: authenticationv1.UserInfo{Username: user},
	}}
}

// With the gate off, a delete is admitted as it always was.
func TestDeleteIsAdmittedWithTheGateOff(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.GuardInUseCrateRemoval, false)
	h, user, addonApp, _ := removalCluster(t, true)
	for _, app := range []*v1beta1.Application{user, addonApp} {
		assert.True(t, h.Handle(context.Background(), deleteRequest(t, app, "alice")).Allowed)
	}
}

// With the gate on, deleting the Application that installs an addon, or the
// addon's own, is refused while an Application uses one of its crates, and
// the refusal names the definition, the user and the way to go ahead.
func TestDeleteRemovingACrateInUseIsRefused(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.GuardInUseCrateRemoval, true)
	h, user, addonApp, _ := removalCluster(t, true)
	for _, app := range []*v1beta1.Application{user, addonApp} {
		resp := h.Handle(context.Background(), deleteRequest(t, app, "alice"))
		require.False(t, resp.Allowed, "deleting %s", app.Name)
		assert.Contains(t, resp.Result.Message, "removes crate aws-s3")
		assert.Contains(t, resp.Result.Message, "aws-s3/v1/bucket (used by team-a/shop)")
		assert.Contains(t, resp.Result.Message, oam.AnnotationAllowInUseRemoval+`="true"`)
	}

	h, _, addonApp, crateApp := removalCluster(t, true)
	require.NoError(t, h.Client.Delete(context.Background(), addonApp))
	resp := h.Handle(context.Background(), deleteRequest(t, crateApp, "alice"))
	require.False(t, resp.Allowed, "a crate Application nothing restores is refused like any other installer")
	assert.Contains(t, resp.Result.Message, "removes crate aws-s3")
}

func TestDeleteRemovingACrateInUseIsAdmitted(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.GuardInUseCrateRemoval, true)
	ctx := context.Background()

	t.Run("nothing uses the crate", func(t *testing.T) {
		h, user, _, _ := removalCluster(t, false)
		assert.True(t, h.Handle(ctx, deleteRequest(t, user, "alice")).Allowed)
	})
	t.Run("annotated to delete anyway", func(t *testing.T) {
		h, user, _, _ := removalCluster(t, true)
		user.Annotations = map[string]string{oam.AnnotationAllowInUseRemoval: "true"}
		assert.True(t, h.Handle(ctx, deleteRequest(t, user, "alice")).Allowed)
	})
	t.Run("vela-core's own delete, cascading from one admitted", func(t *testing.T) {
		h, _, addonApp, _ := removalCluster(t, true)
		assert.True(t, h.Handle(ctx, deleteRequest(t, addonApp, removalController)).Allowed)
	})
	t.Run("a crate Application, which the addon restores", func(t *testing.T) {
		h, _, _, crateApp := removalCluster(t, true)
		assert.True(t, h.Handle(ctx, deleteRequest(t, crateApp, "alice")).Allowed)
	})
	t.Run("an Application already being deleted", func(t *testing.T) {
		h, user, _, _ := removalCluster(t, true)
		now := metav1.Now()
		user.DeletionTimestamp = &now
		user.Finalizers = []string{oam.FinalizerResourceTracker}
		assert.True(t, h.Handle(ctx, deleteRequest(t, user, "alice")).Allowed)
	})
	t.Run("in a namespace being deleted", func(t *testing.T) {
		h, user, _, _ := removalCluster(t, true)
		ns := &corev1.Namespace{}
		require.NoError(t, h.Client.Get(ctx, client.ObjectKey{Name: "team-a"}, ns))
		ns.Status.Phase = corev1.NamespaceTerminating
		require.NoError(t, h.Client.Status().Update(ctx, ns))
		assert.True(t, h.Handle(ctx, deleteRequest(t, user, "alice")).Allowed)
	})
	t.Run("an Application that installs nothing", func(t *testing.T) {
		h, _, _, _ := removalCluster(t, true)
		shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}}
		assert.True(t, h.Handle(ctx, deleteRequest(t, shop, "alice")).Allowed)
	})
}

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

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	ctrlrec "github.com/kubevela/pkg/controller/reconciler"
	"github.com/kubevela/pkg/controller/sharding"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// An Application being deleted is not validated on update, so what it runs may not change: its
// spec, and the labels and annotations that decide what it does, stay as they were admitted. Its
// finalizers and owner references still change freely, or deletion could not finish, and so do
// the keys that only pick its controller or record its identity, its KubeVela version or
// kubectl's last apply, and the names the mutating webhook gives unnamed workflow steps.
func TestTerminatingApplicationKeepsWhatItRuns(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	const controller = "system:serviceaccount:vela-system:kubevela-vela-core"
	h := &ValidatingHandler{Decoder: admission.NewDecoder(scheme), controllerUsername: controller}

	now := metav1.Now()
	terminating := func() *v1beta1.Application {
		app := depthApp(nil)
		app.DeletionTimestamp = &now
		app.Finalizers = []string{"example.com/hold", oam.FinalizerResourceTracker}
		app.Labels = map[string]string{"team": "a"}
		app.Annotations = map[string]string{oam.AnnotationWorkflowRestart: ctrlrec.ValueTrue, oam.AnnotationApplicationUsername: "alice"}
		app.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "owner", UID: "u1"}}
		return app
	}
	updateFrom := func(h *ValidatingHandler, user string, stored, change func(*v1beta1.Application)) admission.Response {
		oldApp, app := terminating(), terminating()
		stored(oldApp)
		stored(app)
		change(app)
		oldRaw, err := json.Marshal(oldApp)
		require.NoError(t, err)
		raw, err := json.Marshal(app)
		require.NoError(t, err)
		return h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update, Namespace: app.Namespace, Name: app.Name,
			Resource: metav1.GroupVersionResource{Group: "core.oam.dev", Version: "v1beta1", Resource: "applications"},
			Object:   runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
			UserInfo: authenticationv1.UserInfo{Username: user},
		}})
	}
	asStored := func(*v1beta1.Application) {}
	updateAs := func(user string, change func(*v1beta1.Application)) admission.Response {
		return updateFrom(h, user, asStored, change)
	}
	update := func(change func(*v1beta1.Application)) admission.Response { return updateAs("alice", change) }

	for name, change := range map[string]func(*v1beta1.Application){
		"a new workflow step": func(a *v1beta1.Application) {
			a.Spec.Workflow.Steps = append(a.Spec.Workflow.Steps, wfTypesv1alpha1.WorkflowStep{
				WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "cli", Type: "vela-cli"}})
		},
		"a condition nested too deeply": func(a *v1beta1.Application) { a.Spec.Workflow.Steps[0].If = deepCUE },
		"a new annotation":              func(a *v1beta1.Application) { a.Annotations["crates.oam.dev/install-namespace"] = "vela-system" },
		"a changed label":               func(a *v1beta1.Application) { a.Labels["team"] = "b" },
		"an annotation removed":         func(a *v1beta1.Application) { delete(a.Annotations, oam.AnnotationWorkflowRestart) },
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			resp := update(change)
			require.False(t, resp.Allowed)
			require.Contains(t, resp.Result.Message, "is being deleted")
		})
	}

	for name, change := range map[string]func(*v1beta1.Application){
		"a finalizer removed":        func(a *v1beta1.Application) { a.Finalizers = a.Finalizers[:1] },
		"every finalizer removed":    func(a *v1beta1.Application) { a.Finalizers = nil },
		"an owner reference removed": func(a *v1beta1.Application) { a.OwnerReferences = nil },
		"the identity annotation":    func(a *v1beta1.Application) { a.Annotations[oam.AnnotationApplicationUsername] = "bob" },
		"nothing":                    func(*v1beta1.Application) {},
		"a shard scheduled":          func(a *v1beta1.Application) { a.Labels[sharding.LabelKubeVelaScheduledShardID] = "shard-1" },
		"paused":                     func(a *v1beta1.Application) { a.Labels[ctrlrec.LabelPause] = ctrlrec.ValueTrue },
		"unpinned from a controller version": func(a *v1beta1.Application) {
			a.Annotations[oam.AnnotationControllerRequirement] = "Disabled"
		},
		"kubectl replace rewriting its last-applied record": func(a *v1beta1.Application) {
			a.Annotations[corev1.LastAppliedConfigAnnotation] = `{"kind":"Application"}`
		},
		"its KubeVela version record": func(a *v1beta1.Application) { a.Annotations[oam.AnnotationKubeVelaVersion] = "v1.12.1" },
	} {
		t.Run("admitted: "+name, func(t *testing.T) {
			resp := update(change)
			require.True(t, resp.Allowed, "%v", resp.Result)
		})
	}

	// vela-core removes its finalizer with an update of the whole object, which may carry
	// metadata it set while reconciling; the spec is its author's, so that still may not change.
	t.Run("admitted: vela-core removing its finalizer with metadata it set", func(t *testing.T) {
		resp := updateAs(controller, func(a *v1beta1.Application) {
			a.Finalizers = a.Finalizers[:1]
			a.Annotations[oam.AnnotationKubeVelaVersion] = "v1.12.1"
		})
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
	t.Run("refused: vela-core changing the spec", func(t *testing.T) {
		resp := updateAs(controller, func(a *v1beta1.Application) { a.Spec.Workflow.Steps[0].If = "always" })
		require.False(t, resp.Allowed)
	})

	// The mutating webhook names unnamed workflow steps on every write, so an Application stored
	// without those names (written while the webhook was off) arrives with them on any update.
	unnamed := func(a *v1beta1.Application) {
		a.Spec.Workflow.Steps[0].Name = ""
		a.Spec.Workflow.Steps[0].SubSteps[0].Name = ""
	}
	named := func(change func(*v1beta1.Application)) func(*v1beta1.Application) {
		return func(a *v1beta1.Application) {
			nameWorkflowSteps(a)
			change(a)
		}
	}
	dropFinalizer := func(a *v1beta1.Application) { a.Finalizers = a.Finalizers[:1] }
	t.Run("admitted: a finalizer removed from an Application stored with unnamed steps", func(t *testing.T) {
		resp := updateFrom(h, "alice", unnamed, named(dropFinalizer))
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
	t.Run("admitted: vela-core removing its finalizer from an Application stored with unnamed steps", func(t *testing.T) {
		resp := updateFrom(h, controller, unnamed, named(func(a *v1beta1.Application) {
			a.Finalizers = a.Finalizers[:1]
			a.Annotations[oam.AnnotationKubeVelaVersion] = "v1.12.1"
		}))
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
	t.Run("refused: an unnamed step given another name", func(t *testing.T) {
		resp := updateFrom(h, "alice", unnamed, named(func(a *v1beta1.Application) { a.Spec.Workflow.Steps[0].Name = "renamed" }))
		require.False(t, resp.Allowed)
	})
	t.Run("refused: a step added to an Application stored with unnamed steps", func(t *testing.T) {
		resp := updateFrom(h, "alice", unnamed, named(func(a *v1beta1.Application) {
			a.Spec.Workflow.Steps = append(a.Spec.Workflow.Steps, wfTypesv1alpha1.WorkflowStep{
				WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Type: "vela-cli"}})
		}))
		require.False(t, resp.Allowed)
	})

	// When vela-core's own identity could not be resolved (its kubeconfig names neither a service
	// account nor a client certificate), its finalizer removal still goes through.
	t.Run("admitted: vela-core removing its finalizer when its identity is unknown", func(t *testing.T) {
		unknown := &ValidatingHandler{Decoder: h.Decoder}
		resp := updateFrom(unknown, controller, asStored, func(a *v1beta1.Application) {
			a.Finalizers = a.Finalizers[:1]
			a.Annotations[oam.AnnotationKubeVelaVersion] = "v1.12.1"
		})
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
}

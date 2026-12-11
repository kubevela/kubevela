/*
Copyright 2022 The KubeVela Authors.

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
	"fmt"
	"net/http"

	"github.com/kubevela/pkg/controller/sharding"
	"github.com/pkg/errors"
	admissionv1 "k8s.io/api/admission/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"k8s.io/utils/strings/slices"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// MutatingHandler adding user info to application annotations
type MutatingHandler struct {
	skipUsers []string
	Decoder   admission.Decoder
}

var _ admission.Handler = &MutatingHandler{}

type appMutator func(ctx context.Context, req admission.Request, oldApp *v1beta1.Application, newApp *v1beta1.Application) (bool, error)

// identityAnnotations name the identity an Application runs as, and the signature that shows
// this handler stamped it. Only this handler writes them.
var identityAnnotations = []string{oam.AnnotationApplicationUsername, oam.AnnotationApplicationGroup,
	oam.AnnotationApplicationIdentitySignature}

func (h *MutatingHandler) handleIdentity(_ context.Context, req admission.Request, oldApp *v1beta1.Application, app *v1beta1.Application) (bool, error) {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		// Authentication is disabled: the impersonating round tripper is not wired,
		// so these annotations carry no privilege. Strip any user-supplied identity
		// annotations to prevent them lingering as forged identity if the feature is
		// later enabled. See issue #7139 (privilege escalation via app.oam.dev/group).
		modified := false
		for _, annotation := range []string{
			oam.AnnotationApplicationUsername,
			oam.AnnotationApplicationGroup,
			oam.AnnotationApplicationServiceAccountName,
		} {
			if _, exists := app.Annotations[annotation]; exists {
				delete(app.Annotations, annotation)
				modified = true
			}
		}
		return modified, nil
	}

	if slices.Contains(h.skipUsers, req.UserInfo.Username) {
		// vela-core's own writes keep the identity they carry, and get no signature for it:
		// other workloads run under its ServiceAccount, and a signature here would vouch for
		// whatever identity such a request names. A signature it keeps is bound to the spec,
		// so it no longer holds should such a write change the spec.
		return false, nil
	}

	if metav1.HasAnnotation(app.ObjectMeta, oam.AnnotationApplicationServiceAccountName) {
		return false, errors.New("service-account annotation is not permitted when authentication enabled")
	}

	// The Application runs as whoever last wrote what it does. An update that leaves that
	// alone, such as the garbage collector dropping an owner reference or a controller
	// adding a finalizer, is not that: the identity stays as it was, whatever the request
	// carries for it.
	if !h.stampsIdentity(req, oldApp, app) {
		return keepIdentity(oldApp, app), nil
	}
	klog.Infof("[ApplicationMutatingHandler] Setting UserInfo into Application, UserInfo: %v, Application: %s/%s", req.UserInfo, app.GetNamespace(), app.GetName())
	// Handle signs the identity once every mutator has run: the signature covers the spec, and
	// the mutators after this one may still change it.
	auth.SetUserInfoInAnnotation(&app.ObjectMeta, req.UserInfo)
	return true, nil
}

// stampsIdentity reports whether handleIdentity stamps the requester's identity on app: with
// AuthenticateApplication on, for a requester other than vela-core, on a create, and on an
// update that changes what the Application runs.
func (h *MutatingHandler) stampsIdentity(req admission.Request, oldApp, app *v1beta1.Application) bool {
	return utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) &&
		!slices.Contains(h.skipUsers, req.UserInfo.Username) &&
		(req.Operation != admissionv1.Update || changesWhatRuns(oldApp, app))
}

// signIdentity replaces whatever signature app carries with this webhook's over the identity
// app now has, for app's spec as it is and, on an update, the UID of the Application stored. A
// create has no UID yet: its signature names the time it was made instead, which the creation
// time the API server gives the Application must be close to. It reports whether that changed
// app. A webhook that cannot sign leaves none, so a signature never outlives the identity it was
// made for.
func signIdentity(req admission.Request, oldApp, app *v1beta1.Application) bool {
	was, had := app.Annotations[oam.AnnotationApplicationIdentitySignature]
	delete(app.Annotations, oam.AnnotationApplicationIdentitySignature)
	if auth.SignIdentity != nil {
		var uid k8stypes.UID
		if req.Operation == admissionv1.Update && oldApp != nil {
			uid = oldApp.UID
		}
		auth.SignIdentity(&app.ObjectMeta, &app.Spec, uid)
	}
	is, has := app.Annotations[oam.AnnotationApplicationIdentitySignature]
	return had != has || was != is
}

// changesWhatRuns is true for an update to the spec, the labels or the annotations, the
// identity annotations aside: the parts of an Application that decide what it does. The rest of
// the metadata (owner references, finalizers, managed fields) decides nothing the Application
// runs.
func changesWhatRuns(oldApp, app *v1beta1.Application) bool {
	return !apiequality.Semantic.DeepEqual(oldApp.Spec, app.Spec) ||
		!apiequality.Semantic.DeepEqual(oldApp.Labels, app.Labels) ||
		!apiequality.Semantic.DeepEqual(withoutIdentity(oldApp.Annotations), withoutIdentity(app.Annotations))
}

func withoutIdentity(annotations map[string]string) map[string]string {
	out := make(map[string]string, len(annotations))
	for k, v := range annotations {
		if !slices.Contains(identityAnnotations, k) {
			out[k] = v
		}
	}
	return out
}

// keepIdentity sets app's identity annotations to oldApp's, absent ones included, and reports
// whether that changed app.
func keepIdentity(oldApp, app *v1beta1.Application) bool {
	modified := false
	for _, key := range identityAnnotations {
		was, had := oldApp.Annotations[key]
		is, has := app.Annotations[key]
		switch {
		case had && (!has || is != was):
			metav1.SetMetaDataAnnotation(&app.ObjectMeta, key, was)
			modified = true
		case !had && has:
			delete(app.Annotations, key)
			modified = true
		}
	}
	return modified
}

func (h *MutatingHandler) handleWorkflow(_ context.Context, _ admission.Request, _ *v1beta1.Application, app *v1beta1.Application) (modified bool, err error) {
	return nameWorkflowSteps(app), nil
}

// nameWorkflowSteps names app's unnamed workflow steps and sub-steps after their position, and
// reports whether it named any.
func nameWorkflowSteps(app *v1beta1.Application) (modified bool) {
	if app.Spec.Workflow != nil {
		for i, step := range app.Spec.Workflow.Steps {
			if step.Name == "" {
				app.Spec.Workflow.Steps[i].Name = fmt.Sprintf("step-%d", i)
				modified = true
			}
			for j, sub := range step.SubSteps {
				if sub.Name == "" {
					app.Spec.Workflow.Steps[i].SubSteps[j].Name = fmt.Sprintf("step-%d-%d", i, j)
					modified = true
				}
			}
		}
	}
	return modified
}

func (h *MutatingHandler) handleSharding(_ context.Context, _ admission.Request, oldApp *v1beta1.Application, newApp *v1beta1.Application) (bool, error) {
	if sharding.EnableSharding && !utilfeature.DefaultMutableFeatureGate.Enabled(features.DisableWebhookAutoSchedule) {
		oid, scheduled := sharding.GetScheduledShardID(oldApp)
		_, newScheduled := sharding.GetScheduledShardID(newApp)
		if scheduled && !newScheduled {
			klog.Infof("inherit old shard-id %s for app %s/%s", oid, newApp.Namespace, newApp.Name)
			sharding.SetScheduledShardID(newApp, oid)
			return true, nil
		}
		return sharding.DefaultScheduler.Get().Schedule(newApp), nil
	}
	return false, nil
}

// Handle mutate application
func (h *MutatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	oldApp, newApp := &v1beta1.Application{}, &v1beta1.Application{}
	if err := h.Decoder.Decode(req, newApp); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if len(req.OldObject.Raw) > 0 {
		if err := h.Decoder.DecodeRaw(req.OldObject, oldApp); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}

	modified := false
	stamped := h.stampsIdentity(req, oldApp, newApp)
	for _, handler := range []appMutator{h.handleIdentity, h.handleSharding, h.handleWorkflow} {
		m, err := handler(ctx, req, oldApp, newApp)
		if err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if m {
			modified = true
		}
	}
	// The signature covers the spec, so it is made again over the spec as the mutators above
	// leave it (handleWorkflow names unnamed steps): that is the spec the API server stores.
	if stamped && signIdentity(req, oldApp, newApp) {
		modified = true
	}
	if !modified {
		return admission.Patched("")
	}

	bs, err := json.Marshal(newApp)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.AdmissionRequest.Object.Raw, bs)
}

// RegisterMutatingHandler will register component mutation handler to the webhook
func RegisterMutatingHandler(mgr manager.Manager) {
	server := mgr.GetWebhookServer()
	handler := &MutatingHandler{
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}
	if userInfo := utils.GetUserInfoFromConfig(mgr.GetConfig()); userInfo != nil {
		klog.Infof("[ApplicationMutatingHandler] add skip user %s", userInfo.Username)
		handler.skipUsers = []string{userInfo.Username}
	}
	server.Register("/mutating-core-oam-dev-v1beta1-applications", &webhook.Admission{Handler: handler})
}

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
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// validateDelete refuses, while GuardInUseCrateRemoval is on, deleting an
// Application that removes crates whose definitions other Applications
// still use. vela-core's own deletes are let through: they cascade from an
// Application whose delete was already admitted. So is a delete of an
// Application already being deleted, one in a namespace being deleted,
// which would otherwise never finish, and one of an Application annotated
// app.oam.dev/allow-in-use-removal: "true".
func (h *ValidatingHandler) validateDelete(ctx context.Context, req admission.Request) admission.Response {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.GuardInUseCrateRemoval) || h.fromController(req) || len(req.OldObject.Raw) == 0 {
		return admission.Allowed("")
	}
	app := &v1beta1.Application{}
	if err := h.Decoder.DecodeRaw(req.OldObject, app); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("failed to decode: %w (requestUID=%s)", err, req.UID))
	}
	if app.Namespace == "" {
		app.Namespace = req.Namespace
	}
	if !app.DeletionTimestamp.IsZero() || app.Annotations[oam.AnnotationAllowInUseRemoval] == "true" {
		return admission.Allowed("")
	}
	terminating, err := h.namespaceTerminating(ctx, app.Namespace)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("%w (requestUID=%s)", err, req.UID))
	}
	if terminating {
		return admission.Allowed("")
	}
	// Read from the API server, so an Application written just before this
	// delete is seen.
	cli := h.Client
	if h.Live != nil {
		cli = h.Live
	}
	crates, chain, err := pkgaddon.CratesRemovedBy(ctx, cli, app)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("cannot check which crates deleting Application %s/%s removes: %w (requestUID=%s)", app.Namespace, app.Name, err, req.UID))
	}
	if len(crates) == 0 {
		return admission.Allowed("")
	}
	uses, err := pkgaddon.CrateDefinitionUses(ctx, cli, crates, chain)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("cannot check whether Applications use the crates deleting Application %s/%s removes: %w (requestUID=%s)", app.Namespace, app.Name, err, req.UID))
	}
	if len(uses) == 0 {
		return admission.Allowed("")
	}
	return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", pkgaddon.CrateRemovalRefusal(types.NamespacedName{Namespace: app.Namespace, Name: app.Name}, crates, uses), req.UID))
}

// namespaceTerminating reports whether namespace is being deleted, read
// from the API server.
func (h *ValidatingHandler) namespaceTerminating(ctx context.Context, namespace string) (bool, error) {
	var reader client.Reader = h.Client
	if h.APIReader != nil {
		reader = h.APIReader
	}
	ns := &corev1.Namespace{}
	if err := reader.Get(ctx, client.ObjectKey{Name: namespace}, ns); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("cannot read namespace %s: %w", namespace, err)
	}
	return !ns.DeletionTimestamp.IsZero() || ns.Status.Phase == corev1.NamespaceTerminating, nil
}

/*
 Copyright 2021. The KubeVela Authors.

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

package componentdefinition

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	controller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// MutatingHandler handles ComponentDefinition
type MutatingHandler struct {
	Client client.Client
	// Decoder decodes objects
	Decoder admission.Decoder
	// AutoGenWorkloadDef indicates whether create workloadDef which componentDef refers to
	AutoGenWorkloadDef bool
}

var _ admission.Handler = &MutatingHandler{}

// Handle handles admission requests.
func (h *MutatingHandler) Handle(_ context.Context, req admission.Request) admission.Response {
	obj := &v1beta1.ComponentDefinition{}

	err := h.Decoder.Decode(req, obj)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	// mutate the object
	if err := h.mutate(obj, req.DryRun != nil && *req.DryRun); err != nil {
		klog.ErrorS(err, "failed to mutate the componentDefinition", "name", obj.Name)
		return admission.Errored(http.StatusBadRequest, err)
	}

	marshalled, err := json.Marshal(obj)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	resp := admission.PatchResponseFromRaw(req.AdmissionRequest.Object.Raw, marshalled)
	if len(resp.Patches) > 0 {
		klog.InfoS("admit ComponentDefinition",
			"namespace", obj.Namespace, "name", obj.Name, "patches", util.JSONMarshal(resp.Patches))
	}
	return resp
}

// workloadReference names the WorkloadDefinition a workload kind is served
// as. Definitions live on the hub while the kind may be served by spokes only,
// so a kind the hub does not serve takes the definition's own type, or the
// resource name its kind gives when the type is empty. A kind with no
// apiVersion is refused as unserved.
func workloadReference(mapper meta.RESTMapper, def common.WorkloadGVK, workloadType string) (common.DefinitionReference, error) {
	ref, err := util.ConvertWorkloadGVK2Definition(mapper, def)
	if err == nil || !meta.IsNoMatchError(err) || def.APIVersion == "" {
		return ref, err
	}
	gv, err := schema.ParseGroupVersion(def.APIVersion)
	if err != nil {
		return ref, err
	}
	if workloadType == "" {
		plural, _ := meta.UnsafeGuessKindToResource(gv.WithKind(def.Kind))
		workloadType = plural.GroupResource().String()
	}
	return common.DefinitionReference{Name: workloadType, Version: gv.Version}, nil
}

// Mutate sets all the default value for the ComponentDefinition
func (h *MutatingHandler) Mutate(obj *v1beta1.ComponentDefinition) error {
	return h.mutate(obj, false)
}

// mutate creates nothing on a dry-run: the definition is not stored, and the webhook is
// registered with sideEffects: NoneOnDryRun. The WorkloadDefinition is still submitted as a
// dry-run, so a dry-run fails where the real create would. The type is filled in either way.
func (h *MutatingHandler) mutate(obj *v1beta1.ComponentDefinition, dryRun bool) error {
	klog.InfoS("mutate", "name", obj.Name)

	// If the Type field is not empty, it means that ComponentDefinition refers to an existing WorkloadDefinition
	if obj.Spec.Workload.Type != types.AutoDetectWorkloadDefinition && (obj.Spec.Workload.Type != "" && obj.Spec.Workload.Definition == (common.WorkloadGVK{})) {
		workloadDef := new(v1beta1.WorkloadDefinition)
		return h.Client.Get(context.TODO(), client.ObjectKey{Name: obj.Spec.Workload.Type, Namespace: obj.Namespace}, workloadDef)
	}

	if obj.Spec.Workload.Definition != (common.WorkloadGVK{}) {
		// If only Definition field exists, fill Type field according to Definition.
		defRef, err := workloadReference(h.Client.RESTMapper(), obj.Spec.Workload.Definition, obj.Spec.Workload.Type)
		if err != nil {
			return err
		}

		if obj.Spec.Workload.Type == "" {
			obj.Spec.Workload.Type = defRef.Name
		}

		workloadDef := new(v1beta1.WorkloadDefinition)
		err = h.Client.Get(context.TODO(), client.ObjectKey{Name: defRef.Name, Namespace: obj.Namespace}, workloadDef)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// Create workloadDefinition which componentDefinition refers to
				if h.AutoGenWorkloadDef {
					workloadDef.SetName(defRef.Name)
					workloadDef.SetNamespace(obj.Namespace)
					workloadDef.Spec.Reference = defRef
					var opts []client.CreateOption
					if dryRun {
						opts = append(opts, client.DryRunAll)
					}
					// A request handled at the same time may have created it since the read above.
					return client.IgnoreAlreadyExists(h.Client.Create(context.TODO(), workloadDef, opts...))
				}

				return fmt.Errorf("workloadDefinition %s referenced by componentDefinition is not found, please create the workloadDefinition first", defRef.Name)
			}
			return err
		}
		return nil
	}

	if obj.Spec.Workload.Type == "" {
		obj.Spec.Workload.Type = types.AutoDetectWorkloadDefinition
	}
	return nil
}

// RegisterMutatingHandler will register component mutation handler to the webhook
func RegisterMutatingHandler(mgr manager.Manager, args controller.Args) {
	server := mgr.GetWebhookServer()
	server.Register("/mutating-core-oam-dev-v1beta1-componentdefinitions", &webhook.Admission{
		Handler: &MutatingHandler{
			Client:             mgr.GetClient(),
			Decoder:            admission.NewDecoder(mgr.GetScheme()),
			AutoGenWorkloadDef: args.AutoGenWorkloadDefinition,
		},
	})
}

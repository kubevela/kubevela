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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// carriedDefinitionsComponent is the component an addon installed by the
// addon component carries its definitions in; its own workflow applies them.
const carriedDefinitionsComponent = "addon-definitions"

// withCarriedDefinitions returns h reading, for an addon's own Application,
// the workflow step definitions that Application carries wherever the
// cluster has none, so its workflow may use a step it is about to install.
// Any other Application gets h unchanged.
func (h *ValidatingHandler) withCarriedDefinitions(app *v1beta1.Application) *ValidatingHandler {
	if h.carried || app.Namespace != oam.SystemDefinitionNamespace || !strings.HasPrefix(app.Name, "addon-") {
		return h
	}
	steps := map[string]*unstructured.Unstructured{}
	for _, comp := range app.Spec.Components {
		if comp.Name != carriedDefinitionsComponent || comp.Type != "k8s-objects" || comp.Properties == nil {
			continue
		}
		var props struct {
			Objects []map[string]any `json:"objects"`
		}
		if json.Unmarshal(comp.Properties.Raw, &props) != nil {
			continue
		}
		for _, o := range props.Objects {
			u := &unstructured.Unstructured{Object: o}
			if u.GetKind() != "WorkflowStepDefinition" || u.GroupVersionKind().Group != v1beta1.Group || u.GetName() == "" {
				continue
			}
			if u.GetNamespace() == "" {
				u.SetNamespace(oam.SystemDefinitionNamespace)
			}
			steps[u.GetNamespace()+"/"+u.GetName()] = u
		}
	}
	if len(steps) == 0 {
		return h
	}
	c := *h
	c.carried = true
	c.Client = &carriedReader{Client: h.Client, steps: steps}
	if h.Live != nil {
		c.Live = &carriedReader{Client: h.Live, steps: steps}
	}
	return &c
}

// carriedReader answers a Get for a WorkflowStepDefinition the cluster does
// not have from the ones an addon Application carries.
type carriedReader struct {
	client.Client
	steps map[string]*unstructured.Unstructured
}

func (r *carriedReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	err := r.Client.Get(ctx, key, obj, opts...)
	if !apierrors.IsNotFound(err) {
		return err
	}
	u, ok := r.steps[key.Namespace+"/"+key.Name]
	if !ok {
		return err
	}
	switch o := obj.(type) {
	case *v1beta1.WorkflowStepDefinition:
		return runtime.DefaultUnstructuredConverter.FromUnstructured(u.DeepCopy().Object, o)
	case *unstructured.Unstructured:
		if o.GetKind() == "WorkflowStepDefinition" {
			u.DeepCopy().DeepCopyInto(o)
			return nil
		}
	}
	return err
}

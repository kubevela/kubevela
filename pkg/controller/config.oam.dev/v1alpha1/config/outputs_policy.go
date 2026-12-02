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

package config

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// The controller applies what a template renders with its own permissions, and a
// namespace-scoped template is written by whoever may write a ConfigTemplate, or a
// config-template-* ConfigMap, in that namespace. So what a template may make the controller
// create depends on who owns it:
//
//   - a namespace-scoped template renders only plain data: ConfigMaps and Secrets, and no
//     service account token;
//   - a system template, which only vela-system holds, renders any namespaced kind;
//   - no template renders a cluster-scoped object, which a namespaced Config cannot own, or an
//     object carrying the metadata admission trusts on the controller's own writes.

// namespaceTemplateOutputKinds are the kinds a namespace-scoped template may render.
var namespaceTemplateOutputKinds = map[schema.GroupVersionKind]bool{
	corev1.SchemeGroupVersion.WithKind("ConfigMap"): true,
	corev1.SchemeGroupVersion.WithKind("Secret"):    true,
}

// trustedOutputAnnotations name the identity an Application runs as. The Application webhook
// stamps them from the requesting user and leaves the controller's own writes alone, so on an
// output they would be taken as stamped.
var trustedOutputAnnotations = []string{
	oam.AnnotationApplicationUsername,
	oam.AnnotationApplicationGroup,
}

// trustedOutputLabels are read by the Config webhook, on the controller's own writes, as the
// namespace a Config is used from.
var trustedOutputLabels = []string{
	oam.LabelAppNamespace,
}

// checkOutputs refuses a render the template's owner is not trusted with. It runs before
// anything is applied, so a refused render creates nothing.
func checkOutputs(mapper meta.RESTMapper, tmpl *legacyconfig.ResolvedTemplate, secret *corev1.Secret, outputs []*unstructured.Unstructured) error {
	if tmpl == nil {
		return nil
	}
	system := tmpl.EffectiveScope() == configv1alpha1.ConfigTemplateScopeSystem
	if !system && secret != nil && secret.Type == corev1.SecretTypeServiceAccountToken {
		return fmt.Errorf("config template %s/%s is namespace-scoped: template.output must not be a Secret of type %s", tmpl.Namespace, tmpl.Name, corev1.SecretTypeServiceAccountToken)
	}
	for _, obj := range outputs {
		if err := checkOutput(mapper, tmpl, system, obj); err != nil {
			return err
		}
	}
	return nil
}

func checkOutput(mapper meta.RESTMapper, tmpl *legacyconfig.ResolvedTemplate, system bool, obj *unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()
	described := fmt.Sprintf("template.outputs object %s %s", gvk.Kind, obj.GetName())

	for _, key := range trustedOutputAnnotations {
		if _, ok := obj.GetAnnotations()[key]; ok {
			return fmt.Errorf("%s must not set the annotation %s", described, key)
		}
	}
	for _, key := range trustedOutputLabels {
		if _, ok := obj.GetLabels()[key]; ok {
			return fmt.Errorf("%s must not set the label %s", described, key)
		}
	}

	if !system {
		if !namespaceTemplateOutputKinds[gvk] {
			return fmt.Errorf("config template %s/%s is namespace-scoped: %s (%s) is refused, template.outputs may hold only ConfigMaps and Secrets; other kinds need a system template in %s",
				tmpl.Namespace, tmpl.Name, described, gvk.GroupVersion(), apitypes.DefaultKubeVelaNS)
		}
		if gvk.Kind == "Secret" {
			if secretType, _, _ := unstructured.NestedString(obj.Object, "type"); secretType == string(corev1.SecretTypeServiceAccountToken) {
				return fmt.Errorf("config template %s/%s is namespace-scoped: %s must not be of type %s", tmpl.Namespace, tmpl.Name, described, corev1.SecretTypeServiceAccountToken)
			}
		}
		return nil
	}

	mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return fmt.Errorf("%s (%s): %w", described, gvk.GroupVersion(), err)
	}
	if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
		return fmt.Errorf("%s (%s) is cluster-scoped: template.outputs may hold only namespaced objects, which the Config owns", described, gvk.GroupVersion())
	}
	return nil
}

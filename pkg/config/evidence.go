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
	"context"
	"encoding/json"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/types"
)

// What a legacy config Secret says about its binding and its outputs is written by whoever may
// write the Secret, so migration and the Config controller take it on evidence a tenant cannot
// make after the upgrade. The upgrade is dated by the Config CRD, which 1.12 introduced: from
// then on KubeVela writes configs as Config CRs (the create-config step writes a legacy Secret
// only while the Config kind is not served), so a legacy Secret created after the CRD existed
// was not written by a 1.11 KubeVela. What an older Secret says is taken only as the upgrade
// record has it (upgrade_record.go): managedFields cannot date a write, since a client that
// sends them replaces their times. Whatever a tenant could write before the upgrade they could
// use in 1.11 as well, which is what migration keeps.

// configCRDName is the CustomResourceDefinition whose creation dates the upgrade.
const configCRDName = "configs." + configv1alpha1.Group

// ConfigKindCreated returns when the Config CRD was created, the upgrade's date. It is a
// variable so tests, whose CRDs are installed before anything else, can date the upgrade.
var ConfigKindCreated = func(ctx context.Context, r client.Reader) (time.Time, error) {
	crd := &metav1.PartialObjectMetadata{}
	crd.SetGroupVersionKind(apiextensionsv1.SchemeGroupVersion.WithKind("CustomResourceDefinition"))
	if err := r.Get(ctx, client.ObjectKey{Name: configCRDName}, crd); err != nil {
		return time.Time{}, err
	}
	return crd.CreationTimestamp.Time, nil
}

// legacyBindingFields are the fields of a legacy config Secret that carry its binding, its
// outputs and its properties: all of data (objects-reference, input-properties, the rendered
// values) and the labels and annotation naming the template. Migration's own writes to the
// Secret (its mark, the owner reference, migrated-to) touch none of them.
var legacyBindingFields = [][]string{
	{"f:data"},
	{"f:stringData"},
	{"f:metadata", "f:annotations", "f:" + types.AnnotationConfigTemplateNamespace},
	{"f:metadata", "f:labels", "f:" + types.LabelConfigType},
	{"f:metadata", "f:labels", "f:" + types.LabelConfigCatalog},
}

// LegacySecretPredates reports a legacy config Secret whose binding and data, by its
// managedFields, were last written before cutoff (ConfigKindCreated): it was created before
// then, and no managedFields entry dated since then holds legacyBindingFields. A writer who
// sends managedFields sets those dates, so this is no evidence on its own: it only keeps out of
// the upgrade record (LegacyDigests) what was plainly written between the upgrade and the
// record. A Secret with no managedFields cannot be dated and does not predate anything; a zero
// cutoff (the CRD could not be read) leaves no Secret predating it.
func LegacySecretPredates(secret metav1.Object, cutoff time.Time) bool {
	if cutoff.IsZero() || !secret.GetCreationTimestamp().Time.Before(cutoff) {
		return false
	}
	entries := secret.GetManagedFields()
	if len(entries) == 0 {
		return false
	}
	for _, entry := range entries {
		if entry.Time != nil && entry.Time.Time.Before(cutoff) {
			continue
		}
		if ownsAny(entry, legacyBindingFields) {
			return false
		}
	}
	return true
}

// ownsAny reports whether entry owns any of paths, or anything under one. An entry whose fields
// do not parse owns everything.
func ownsAny(entry metav1.ManagedFieldsEntry, paths [][]string) bool {
	if entry.FieldsV1 == nil {
		return false
	}
	var fields map[string]any
	if err := json.Unmarshal(entry.FieldsV1.GetRawBytes(), &fields); err != nil {
		return true
	}
	for _, path := range paths {
		node := fields
		found := true
		for _, key := range path {
			child, ok := node[key].(map[string]any)
			if !ok {
				found = false
				break
			}
			node = child
		}
		if found {
			return true
		}
	}
	return false
}

// LegacyOutputAdoptable reports an object a legacy config Secret lists in objects-reference
// that may be taken over as that config's output: created no earlier than the Secret (the
// legacy factory writes the Secret and then its outputs, so an older object was there before
// the config, an administrator's quota or role binding say), and, unless the operator vouched
// for unverified configs, before cutoff (an object created after the upgrade was not created
// by a 1.11 KubeVela for this config). The API server sets creation timestamps to the second;
// an object created in the Secret's second counts as the config's.
func LegacyOutputAdoptable(secret, obj metav1.Object, cutoff time.Time, vouched bool) bool {
	if LegacyOutputPredates(secret, obj) {
		return false
	}
	return vouched || (!cutoff.IsZero() && obj.GetCreationTimestamp().Time.Before(cutoff))
}

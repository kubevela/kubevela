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

package util_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// A pinned type "<name>@v<version>" names the revision "<name>-v<version>". A definition whose own
// name starts "<name>-v" has revisions with that prefix too: "sidecar@vault-v1" names
// "sidecar-vault-v1", a revision of "sidecar-vault". Admission checks "sidecar", so only a
// revision of "sidecar", from the namespace "sidecar" is found in, may load.
func TestPinnedTypeLoadsOnlyARevisionOfTheDefinitionItNames(t *testing.T) {
	sys := oam.SystemDefinitionNamespace
	trait := func(name, namespace string) *v1beta1.TraitDefinition {
		return &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	}
	comp := func(name, namespace string) *v1beta1.ComponentDefinition {
		return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	}
	traitRev := func(name, namespace, owner, label string) *v1beta1.DefinitionRevision {
		rev := &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.TraitType, TraitDefinition: *trait(owner, namespace)}}
		if label != "" {
			rev.Labels = map[string]string{oam.LabelTraitDefinitionName: label}
		}
		return rev
	}
	compRev := func(name, namespace, owner string) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace,
			Labels: map[string]string{oam.LabelComponentDefinitionName: owner}},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.ComponentType, ComponentDefinition: *comp(owner, namespace)}}
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		trait("sidecar", sys), traitRev("sidecar-v1", sys, "sidecar", "sidecar"),
		trait("sidecar-vault", sys), traitRev("sidecar-vault-v1", sys, "sidecar-vault", "sidecar-vault"),
		trait("my-vault", sys), traitRev("my-vault-v1", sys, "my-vault", "my-vault"),
		trait("relabelled", sys), traitRev("relabelled-v1", sys, "relabelled", "other"),
		traitRev("unlabelled-v1", sys, "unlabelled", ""),
		comp("semver", sys), compRev("semver-v1.2.3", sys, "semver"),
		comp("semver-vault", sys), compRev("semver-vault-v1.2.3", sys, "semver-vault"),
		comp("aws", sys), comp("aws-v1-s3", sys), compRev("aws-v1-s3-v1", sys, "aws-v1-s3"),
		// tenant-a has its own "shadow"; vela-system's "shadow" has the revision.
		comp("shadow", "tenant-a"), comp("shadow", sys), compRev("shadow-v1", sys, "shadow"),
		comp("local", "tenant-a"), compRev("local-v1", "tenant-a", "local"),
		// a definition since deleted keeps its revision
		compRev("gone-v1", sys, "gone"),
		// revisions that hold neither the label nor a copy of their definition
		&v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: "bare-v1", Namespace: sys},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.TraitType}},
		&v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: "bare-vault-v1", Namespace: sys},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.TraitType}},
	).Build()
	ctx := util.SetNamespaceInCtx(context.Background(), "tenant-a")

	for name, tc := range map[string]struct {
		def      client.Object
		typ      string
		owner    string
		refused  string
		notFound bool
	}{
		"its own revision":                                 {def: &v1beta1.TraitDefinition{}, typ: "sidecar@v1", owner: "sidecar"},
		"a revision of a longer name":                      {def: &v1beta1.TraitDefinition{}, typ: "sidecar@vault-v1", refused: `belongs to "sidecar-vault", not "sidecar"`},
		"a name with -v in it":                             {def: &v1beta1.TraitDefinition{}, typ: "my-vault@v1", owner: "my-vault"},
		"a label naming another definition":                {def: &v1beta1.TraitDefinition{}, typ: "relabelled@v1", refused: `belongs to "other", not "relabelled"`},
		"a revision without the label":                     {def: &v1beta1.TraitDefinition{}, typ: "unlabelled@v1", owner: "unlabelled"},
		"a semver pin":                                     {def: &v1beta1.ComponentDefinition{}, typ: "semver@v1.2.3", owner: "semver"},
		"a semver revision of a longer name":               {def: &v1beta1.ComponentDefinition{}, typ: "semver@vault-v1.2.3", refused: `belongs to "semver-vault", not "semver"`},
		"a crate definition's revision":                    {def: &v1beta1.ComponentDefinition{}, typ: "aws@v1-s3-v1", refused: `belongs to "aws-v1-s3", not "aws"`},
		"another namespace's definition of the name":       {def: &v1beta1.ComponentDefinition{}, typ: "shadow@v1", notFound: true},
		"the app namespace's own revision":                 {def: &v1beta1.ComponentDefinition{}, typ: "local@v1", owner: "local"},
		"a revision that names no owner, by its name":      {def: &v1beta1.TraitDefinition{}, typ: "bare@v1", owner: ""},
		"a revision that names no owner, of a longer name": {def: &v1beta1.TraitDefinition{}, typ: "bare@vault-v1", refused: `belongs to "", not "bare"`},
		"a deleted definition's revision":                  {def: &v1beta1.ComponentDefinition{}, typ: "gone@v1", owner: "gone"},
	} {
		t.Run(name, func(t *testing.T) {
			err := util.GetCapabilityDefinition(ctx, cli, tc.def, tc.typ, nil)
			switch {
			case tc.refused != "":
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.refused)
			case tc.notFound:
				require.Error(t, err)
				assert.True(t, apierrors.IsNotFound(err), "%v", err)
			default:
				require.NoError(t, err)
				assert.Equal(t, tc.owner, tc.def.GetName())
			}
		})
	}
}

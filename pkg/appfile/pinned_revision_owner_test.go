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

package appfile

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// A pinned type renders only a revision of the definition it names, so the template the
// controller renders is one of the definition admission checked.
func TestPinnedTypeRendersOnlyItsOwnDefinitionsRevision(t *testing.T) {
	sys := oam.SystemDefinitionNamespace
	traitRev := func(name, owner, template string) *v1beta1.DefinitionRevision {
		def := traitDef(owner, "", template)
		def.Namespace = sys
		return &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys,
			Labels: map[string]string{oam.LabelTraitDefinitionName: owner}},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.TraitType, TraitDefinition: *def}}
	}
	compRev := func(name, owner, template string) *v1beta1.DefinitionRevision {
		def := namedDef(owner, template)
		def.Namespace = sys
		return &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys,
			Labels: map[string]string{oam.LabelComponentDefinitionName: owner}},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.ComponentType, ComponentDefinition: *def}}
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		traitRev("sidecar-v1", "sidecar", "outputs: own: {}"),
		traitRev("sidecar-vault-v1", "sidecar-vault", "outputs: vault: {}"),
		compRev("aws-v1-s3-v1", "aws-v1-s3", "output: {}"),
	).Build()
	ctx := util.SetNamespaceInCtx(context.Background(), "tenant-a")

	tmpl, err := LoadTemplate(ctx, cli, "sidecar@v1", types.TypeTrait, nil)
	require.NoError(t, err)
	require.Equal(t, "outputs: own: {}", tmpl.TemplateStr)

	_, err = LoadTemplate(ctx, cli, "sidecar@vault-v1", types.TypeTrait, nil)
	require.ErrorContains(t, err, `belongs to "sidecar-vault", not "sidecar"`)

	_, err = LoadTemplate(ctx, cli, "aws@v1-s3-v1", types.TypeComponentDefinition, nil)
	require.ErrorContains(t, err, `belongs to "aws-v1-s3", not "aws"`)
}

// An ApplicationRevision recorded before the live lookup checked the owner may hold another
// definition's revision under a pin. Replaying it is refused the same way.
func TestPinnedTypeIsNotReplayedFromAnotherDefinitionsCopy(t *testing.T) {
	trait := func(name string) *v1beta1.TraitDefinition {
		return traitDef(name, "", "outputs: "+strings.ReplaceAll(name, "-", "")+": {}")
	}
	apprev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1"}}
	apprev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{
		"sidecar@v1":       trait("sidecar"),
		"sidecar@vault-v1": trait("sidecar-vault"),
	}
	tmpl, err := LoadTemplateFromRevision("sidecar@v1", types.TypeTrait, apprev, nil)
	require.NoError(t, err)
	require.Equal(t, "outputs: sidecar: {}", tmpl.TemplateStr)

	_, err = LoadTemplateFromRevision("sidecar@vault-v1", types.TypeTrait, apprev, nil)
	require.ErrorContains(t, err, `is definition "sidecar-vault", not "sidecar"`)
}

// A crate type "<crate>/<line>/<name>@v<version>" is recorded under its definition's installed
// name, "<crate>-<line>-<name>@v<version>". The copy there must be of "<crate>-<line>-<name>".
func TestPinnedCrateTypeIsNotReplayedFromAnotherDefinitionsCopy(t *testing.T) {
	allowCrateRevisionPins(t)
	comp := func(name string) *v1beta1.ComponentDefinition { return namedDef(name, "output: {}") }
	apprev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1"}}
	apprev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{
		"aws-v1-s3@v1":       comp("aws-v1-s3"),
		"aws-v1-s3@vault-v1": comp("aws-v1-s3-vault"),
	}
	_, err := LoadTemplateFromRevision("aws/v1/s3@v1", types.TypeComponentDefinition, apprev, nil)
	require.NoError(t, err)

	_, err = LoadTemplateFromRevision("aws/v1/s3@vault-v1", types.TypeComponentDefinition, apprev, nil)
	require.ErrorContains(t, err, `is definition "aws-v1-s3-vault", not "aws-v1-s3"`)
}

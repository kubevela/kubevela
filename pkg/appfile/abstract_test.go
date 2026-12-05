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
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
)

// An abstract definition renders only as what a named type extends. Admission refuses naming it
// directly; the render refuses it too, for one that got past admission through a policy or from
// before the definition was marked.
func TestRenderRefusesAnAbstractTypeNamedDirectly(t *testing.T) {
	base := compDef("base", "", "output: {}")
	base.Spec.Abstract = true
	child := compDef("paved", "base", "output: {}")
	abstractTrait := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "base-trait"}}
	abstractTrait.Spec.Abstract = true

	p := NewApplicationParser(fake.NewClientBuilder().Build())

	_, err := p.convertTemplate2Component("c", "base", types.TypeComponentDefinition, nil, &Template{ComponentDefinition: base})
	require.ErrorContains(t, err, "component base is abstract and cannot be used directly")

	_, err = p.convertTemplate2Trait("base-trait", nil, &Template{TraitDefinition: abstractTrait})
	require.ErrorContains(t, err, "trait base-trait is abstract and cannot be used directly")

	// A child names itself; the abstract base it extends is only an ancestor.
	_, err = p.convertTemplate2Component("c", "paved", types.TypeComponentDefinition, nil,
		&Template{ComponentDefinition: child, Ancestors: []inherit.Level{{Name: "base", Template: "output: {}"}}})
	require.NoError(t, err)

	// An Application's dry run shows what the controller would do.
	dry := NewDryRunApplicationParser(fake.NewClientBuilder().Build(), nil)
	_, err = dry.convertTemplate2Component("c", "base", types.TypeComponentDefinition, nil, &Template{ComponentDefinition: base})
	require.ErrorContains(t, err, "is abstract and cannot be used directly")

	// A definition test may be testing the base itself.
	test := NewDryRunApplicationParser(fake.NewClientBuilder().Build(), nil).AllowAbstract()
	_, err = test.convertTemplate2Component("c", "base", types.TypeComponentDefinition, nil, &Template{ComponentDefinition: base})
	require.NoError(t, err)
	_, err = test.convertTemplate2Trait("base-trait", nil, &Template{TraitDefinition: abstractTrait})
	require.NoError(t, err)
}

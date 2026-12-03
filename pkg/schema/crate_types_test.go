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

package schema

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// kitMeta is the metadata the crate render service stamps on the kit crate's
// v1 definition name.
func kitMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        naming.DefinitionName("kit", "v1", name),
		Namespace:   "vela-system",
		Labels:      naming.IdentityLabels("kit", "v1", name),
		Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName("kit", "v1", name)},
	}
}

// A component and a trait named in Form 3 type the component's reads.
func TestProducedForAForm3Reference(t *testing.T) {
	cli := definitionsClient(t,
		&v1beta1.ComponentDefinition{ObjectMeta: kitMeta("server"), Spec: v1beta1.ComponentDefinitionSpec{
			Crate: "kit", APIVersion: "v1",
			Schematic: cueSchematic("output: {apiVersion: \"apps/v1\", kind: \"Deployment\", spec: replicas: parameter.replicas}\nparameter: replicas: *1 | int\n"),
		}},
		&v1beta1.TraitDefinition{ObjectMeta: kitMeta("ingress"), Spec: v1beta1.TraitDefinitionSpec{
			Crate: "kit", APIVersion: "v1",
			Schematic: cueSchematic("outputs: ingress: {apiVersion: \"networking.k8s.io/v1\", kind: \"Ingress\", spec: host: parameter.host}\nparameter: host: string\n"),
		}},
	)
	produced := ProducedFor(context.Background(), cli, "default", []common.ApplicationComponent{{
		Name: "web", Type: "kit/v1/server", Traits: []common.ApplicationTrait{{Type: "kit/v1/ingress"}},
	}}, nil)

	k, ok := ComponentReadKind(produced, readOf(t, "component.web.output.spec.replicas"))
	require.True(t, ok)
	require.Equal(t, cue.IntKind, k)
	k, ok = ComponentReadKind(produced, readOf(t, "component.web.outputs.ingress.spec.host"))
	require.True(t, ok)
	require.Equal(t, cue.StringKind, k)
}

// A source named in Form 3 is read from its crate-backed definition.
func TestSourceSchemaTextForAForm3Reference(t *testing.T) {
	cli := definitionsClient(t, &v1beta1.SourceDefinition{ObjectMeta: kitMeta("lookup"), Spec: v1beta1.SourceDefinitionSpec{
		Crate: "kit", APIVersion: "v1",
		Schematic: cueSchematic("schema: {region: string}\nparameter: {}\n"),
	}})
	text, err := SourceSchemaText(context.Background(), cli, "default", "kit/v1/lookup", nil)
	require.NoError(t, err)
	require.Contains(t, text, "region")
}

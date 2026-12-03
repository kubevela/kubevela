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

package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// An abstract definition is listed under --include-abstract, marked in an
// ABSTRACT column.
func TestICDefinitionListMarksAbstractDefinitions(t *testing.T) {
	c := initArgs()
	cli, err := c.GetClient()
	require.NoError(t, err)
	require.NoError(t, cli.Create(context.Background(), &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "base-scaler", Namespace: VelaTestNamespace},
		Spec:       v1beta1.TraitDefinitionSpec{Abstract: true},
	}))
	require.NoError(t, cli.Create(context.Background(), &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: VelaTestNamespace}}))

	cmd := NewDefinitionListCommand(c)
	initCommand(cmd)
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetArgs([]string{"-n", VelaTestNamespace, "--include-abstract"})
	require.NoError(t, cmd.Execute())
	require.Contains(t, out.String(), "ABSTRACT")
	require.Regexp(t, `base-scaler\s+TraitDefinition\s+\S+\s+yes`, out.String())
	require.Regexp(t, `scaler\s+TraitDefinition\s+\S+\s*\n`, out.String())
}

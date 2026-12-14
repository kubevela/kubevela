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
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// TestValidationContextRecordsDefinition checks that the context parameter
// validation compiles with, which does not go through EvalContext, records the
// definition being rendered, so a platform-tier definition is not confined as
// a tenant one while the Application is admitted.
func TestValidationContextRecordsDefinition(t *testing.T) {
	app := &Appfile{Name: "app", Namespace: "team-a", Context: context.Background()}
	for _, tc := range []struct {
		namespace string
		tier      renderscope.Tier
	}{
		{oam.SystemDefinitionNamespace, renderscope.TierPlatform},
		{"team-a", renderscope.TierTenant},
	} {
		def := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: tc.namespace}}
		wl := &Component{Name: "c", Type: "worker", FullTemplate: &Template{ComponentDefinition: def}}
		s, ok := renderscope.From(validationContext(GenerateContextDataFromAppFile(app, wl.Name), wl).GetCtx())
		require.True(t, ok)
		require.Equal(t, "team-a", s.AppNamespace)
		require.Equal(t, "worker", s.Definition.Name)
		require.Equal(t, tc.namespace, s.Definition.Namespace)
		require.Equal(t, tc.tier, s.Tier)
	}
}

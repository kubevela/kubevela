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

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// A definition loaded from a revision is in the namespace the revision is in, whatever
// namespace its stored copy names.
func TestRevisionDefinitionTakesTheRevisionNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	rev := func(ns, copyNS string) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "audit-v1", Namespace: ns},
			Spec: v1beta1.DefinitionRevisionSpec{
				DefinitionType:   common.PolicyType,
				Revision:         1,
				PolicyDefinition: v1beta1.PolicyDefinition{ObjectMeta: metav1.ObjectMeta{Name: "audit", Namespace: copyNS}},
			},
		}
	}
	for _, tc := range []struct{ name, ctxNS, ns, copyNS string }{
		{"a revision in vela-system", "vela-system", "vela-system", "vela-system"},
		{"a revision in a team namespace", "team-a", "team-a", "team-a"},
		{"a copy naming another namespace", "team-a", "team-a", "vela-system"},
		{"a copy naming no namespace", "team-a", "team-a", ""},
		{"a vela-system revision for a team Application", "team-a", "vela-system", "vela-system"},
		{"a vela-system revision whose copy names the team namespace", "team-a", "vela-system", "team-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rev(tc.ns, tc.copyNS)).Build()
			def := &v1beta1.PolicyDefinition{}
			require.NoError(t, util.GetCapabilityDefinition(util.SetNamespaceInCtx(context.Background(), tc.ctxNS), cli, def, "audit@v1", nil))
			require.Equal(t, "audit", def.Name)
			require.Equal(t, tc.ns, def.Namespace)
		})
	}
}

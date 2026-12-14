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
	"testing"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// A policy with no recorded latest revision takes its newest DefinitionRevision. A revision of
// "audit-vault" is named "audit-vault-v<n>", which starts "audit-v" too, but is not audit's.
func TestPolicyVersionInfoTakesOnlyThePolicysOwnRevisions(t *testing.T) {
	rev := func(name, owner string, n int64) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system"},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.PolicyType, Revision: n,
				PolicyDefinition: v1beta1.PolicyDefinition{ObjectMeta: metav1.ObjectMeta{Name: owner}}}}
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	h := &AppHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		rev("audit-v1", "audit", 1), rev("audit-v2", "audit", 2), rev("audit-vault-v7", "audit-vault", 7)).Build()}

	var result RenderedPolicyResult
	h.populateVersionInfo(monitorContext.NewTraceContext(context.Background(), ""), &result,
		&v1beta1.PolicyDefinition{ObjectMeta: metav1.ObjectMeta{Name: "audit", Namespace: "vela-system"}}, "audit")
	assert.Equal(t, "audit-v2", result.DefinitionRevisionName)
	assert.EqualValues(t, 2, result.Revision)
}

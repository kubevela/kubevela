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
	"errors"
	"testing"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
)

// A policy type that cannot be resolved for a failed read fails the render,
// rather than the policy being dropped as if its type named nothing; the
// change check leaves it to the render.
func TestAPolicyTypeThatCannotBeReadFailsTheRender(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationScopedPolicies, true)
	useTestPolicyScopeIndex(t)
	boom := errors.New("boom")
	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*v1beta1.PolicyDefinition); ok {
				return boom
			}
			return c.Get(ctx, key, obj, opts...)
		}}).Build()
	monCtx := monitorContext.NewTraceContext(context.Background(), "test")
	app := crateTaggerApp()
	h := &AppHandler{Client: cli, app: app}

	_, err := h.renderPoliciesForNewRevision(monCtx, app)
	require.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), `resolve policy type "kit/v1/tagger"`)

	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "my-ns"}}
	_, err = h.renderPoliciesFromStoredRevision(monCtx, app, rev)
	require.ErrorIs(t, err, boom)

	changed, _ := h.changedPolicies(monCtx, app, rev)
	assert.Empty(t, changed)
}

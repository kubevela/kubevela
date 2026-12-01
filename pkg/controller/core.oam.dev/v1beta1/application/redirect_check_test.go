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

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A redirect check that could not be made leaves the Redirected condition as
// the last completed check recorded it, rather than reading as permitted.
func TestRedirectCheckFailureKeepsTheRecordedRedirects(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateDefinitionPermissions, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	withUser := auth.AuthenticationWithUser
	auth.AuthenticationWithUser = true
	t.Cleanup(func() { auth.AuthenticationWithUser = withUser })

	denied := `component type "kserve-inference" is redirected to "kserve/v1/inference" (not permitted)`
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "model", Namespace: "default",
		Annotations: map[string]string{oam.AnnotationApplicationUsername: "bob"}}}
	app.Status.SetConditions(condition.Condition{Type: redirectedCondition, Status: corev1.ConditionTrue,
		Reason: condition.ConditionReason(velatypes.ReasonTypeRedirected), Message: denied})

	cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*authorizationv1.SubjectAccessReview); ok {
				return errors.New("the API server is unavailable")
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	rec := &recordingRecorder{}
	r := &Reconciler{Client: cli, Recorder: rec}

	err := r.permitAndRecordRedirects(context.Background(), app, []appfile.TypeReplacement{
		{Kind: "ComponentDefinition", Type: "kserve-inference", ReplacedBy: "kserve/v1/inference"},
	})
	require.ErrorContains(t, err, "the API server is unavailable")
	require.Equal(t, denied, app.Status.GetCondition(redirectedCondition).Message)
	require.Empty(t, rec.events, "an unchecked redirect is not reported as followed")
}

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

package configtemplate

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

// TestMain lets the admission budget guard re-exec this test binary as its
// evaluation child.
func TestMain(m *testing.M) {
	subproc.MaybeRunChild()
	os.Exit(m.Run())
}

func budgetHandle(t *testing.T, template string) (allowed bool, message string) {
	t.Helper()
	ct := &configv1alpha1.ConfigTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "ct-budget", Namespace: "default"},
		Spec:       configv1alpha1.ConfigTemplateSpec{Template: template},
	}
	resp := newHandler(t).Handle(context.Background(), newRequest(t, admissionv1.Create, metav1.GroupVersionResource(configTemplateGVR), ct))
	if resp.Result != nil {
		message = resp.Result.Message
	}
	return resp.Allowed, message
}

// A template that does not compile is admitted (the controller reports it), but
// one whose evaluation exceeds the budget is refused: admitting it would leave
// the controller to evaluate it unbounded.
func TestHandleDeniesTemplatesOverTheEvaluationBudget(t *testing.T) {
	guardtest.Run(t, func(t *testing.T, template string) {
		allowed, msg := budgetHandle(t, template+validTemplate)
		require.False(t, allowed)
		require.Contains(t, msg, guardtest.Denial)
	})
	t.Run("normal template is admitted", func(t *testing.T) {
		guardtest.Enable(t)
		allowed, msg := budgetHandle(t, validTemplate)
		require.True(t, allowed, msg)
	})
}

// A ConfigTemplate re-applied with new labels or annotations keeps the
// template that was judged when it was admitted, so it is evaluated again
// neither in the child nor in-process, even when stored before the guard.
func TestMetadataOnlyUpdateSkipsTheGuard(t *testing.T) {
	guardtest.CheckMetadataOnlyUpdate(t, newHandler(t).Handle, metav1.GroupVersionResource(configTemplateGVR),
		"template: parameter: name: *\"x\" | string\n",
		func(template string) runtime.Object {
			return &configv1alpha1.ConfigTemplate{
				TypeMeta:   metav1.TypeMeta{Kind: "ConfigTemplate", APIVersion: configv1alpha1.SchemeGroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{Name: "ct-builtin", Namespace: "default"},
				Spec:       configv1alpha1.ConfigTemplateSpec{Template: template},
			}
		})
}

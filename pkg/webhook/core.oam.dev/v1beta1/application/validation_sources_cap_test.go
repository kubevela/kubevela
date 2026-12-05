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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// Nothing bounded the bindings an Application declares, and the
// controller resolves and holds every one of them in a render.
func TestValidateSourcesCapsTheBindingsPerApplication(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	for i := 0; i <= maxSourcesPerApplication; i++ {
		app.Spec.Sources = append(app.Spec.Sources, v1beta1.ApplicationSource{Name: fmt.Sprintf("s%d", i), Type: "http-get"})
	}
	errs := (&ValidatingHandler{}).ValidateSources(context.Background(), app)
	require.Len(t, errs, 1)
	require.Equal(t, "spec.sources", errs[0].Field)
	require.Contains(t, errs[0].Error(), fmt.Sprintf("must have at most %d items", maxSourcesPerApplication))
}

func appWithSources(n int) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	for i := 0; i < n; i++ {
		app.Spec.Sources = append(app.Spec.Sources, v1beta1.ApplicationSource{Name: fmt.Sprintf("s%d", i), Type: "http-get"})
	}
	return app
}

func refusedForSourceCount(errs field.ErrorList) bool {
	for _, e := range errs {
		if e.Field == "spec.sources" && e.Type == field.ErrorTypeTooMany {
			return true
		}
	}
	return false
}

// The cap holds at exactly maxSourcesPerApplication on create, and is ratcheted on update: an
// Application admitted with more before the cap existed can still be updated, as long as the
// update does not add sources.
func TestValidateSourcesCapBoundaryAndRatchet(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
	ctx := context.Background()
	over := maxSourcesPerApplication + 1

	require.False(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(maxSourcesPerApplication), nil)), "exactly the cap on create")
	require.True(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(over), nil)), "one over on create")

	old := appWithSources(over)
	relabelled := appWithSources(over)
	relabelled.Labels = map[string]string{"team": "a"}
	require.False(t, refusedForSourceCount(h.validateSources(ctx, relabelled, old)), "an update that keeps the count")

	changed := appWithSources(over)
	changed.Spec.Sources[0].Type = "config-map"
	require.False(t, refusedForSourceCount(h.validateSources(ctx, changed, old)), "an update that changes a source but adds none")

	require.False(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(over-1), appWithSources(over+5))), "an update that removes some")
	require.True(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(over+1), old)), "an update that adds one past the cap")
	require.False(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(maxSourcesPerApplication), appWithSources(1))), "growing up to the cap")
	require.True(t, refusedForSourceCount(h.validateSources(ctx, appWithSources(over), appWithSources(maxSourcesPerApplication))), "growing past the cap")
}

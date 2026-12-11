/*
Copyright 2025 The KubeVela Authors.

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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func policyGates(t *testing.T, appScoped, global bool) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationScopedPolicies, appScoped)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableGlobalPolicies, global)
}

func setAllowSkip(t *testing.T, v bool) {
	orig := commonconfig.AllowSkipGlobalPolicies
	t.Cleanup(func() { commonconfig.AllowSkipGlobalPolicies = orig })
	commonconfig.AllowSkipGlobalPolicies = v
}

func TestValidateSkipGlobalAnnotation(t *testing.T) {
	handler := &ValidatingHandler{}
	app := func(value string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant"}}
		if value != "" {
			a.Annotations = map[string]string{oam.AnnotationSkipGlobalPolicies: value}
		}
		return a
	}
	cases := []struct {
		name     string
		value    string
		allowed  bool
		wantErrs int
	}{
		{"skipping is rejected when global policies are mandatory", "true", false, 1},
		{"no annotation is fine", "", false, 0},
		{"an annotation that does not skip is fine", "false", false, 0},
		{"skipping is admitted when the controller permits it", "true", true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policyGates(t, true, true)
			setAllowSkip(t, tc.allowed)
			errs := handler.ValidateAnnotations(context.Background(), app(tc.value), nil)
			if len(errs) != tc.wantErrs {
				t.Fatalf("got %d errors (%v), want %d", len(errs), errs, tc.wantErrs)
			}
			if tc.wantErrs > 0 && !strings.Contains(errs[0].Error(), "mandatory") {
				t.Fatalf("the error should say global policies are mandatory: %v", errs[0])
			}
		})
	}
}

// skip-global has no effect while either policy gate is off, so it is not refused there.
func TestValidateSkipGlobalAnnotationWithPolicyGatesOff(t *testing.T) {
	handler := &ValidatingHandler{}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant",
		Annotations: map[string]string{oam.AnnotationSkipGlobalPolicies: "true"}}}
	cases := []struct {
		name              string
		appScoped, global bool
	}{
		{"both gates off", false, false},
		{"global policies off", true, false},
		{"application-scoped policies off", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policyGates(t, tc.appScoped, tc.global)
			setAllowSkip(t, false)
			if errs := handler.ValidateAnnotations(context.Background(), app, nil); len(errs) != 0 {
				t.Fatalf("got %v, want the annotation admitted", errs)
			}
		})
	}
}

// An Application that already carries skip-global stays updatable while skips are refused;
// only adding the annotation is refused.
func TestValidateSkipGlobalAnnotationCarriedForward(t *testing.T) {
	policyGates(t, true, true)
	setAllowSkip(t, false)
	handler := &ValidatingHandler{}
	withSkip := func() *v1beta1.Application {
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant",
			Annotations: map[string]string{oam.AnnotationSkipGlobalPolicies: "true"}}}
	}
	if errs := handler.ValidateUpdate(context.Background(), withSkip(), withSkip(), admission.Request{}); len(errs) != 0 {
		t.Fatalf("an update to an app that already skips globals is refused: %v", errs)
	}
	without := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant"}}
	if errs := handler.ValidateUpdate(context.Background(), withSkip(), without, admission.Request{}); len(errs) != 1 {
		t.Fatalf("adding skip-global on update should be refused once, got %v", errs)
	}
}

// app.oam.dev/restart-workflow: a recurring interval below oam.MinWorkflowRestartInterval (zero
// and negative included) added or changed on update is refused; a stored one is carried forward
// and one on create admitted (the controller clamps both). A malformed value is admitted (see
// TestWorkflowRestartAnnotationWarnings); the controller ignores it.
func TestValidateRestartWorkflowAnnotation(t *testing.T) {
	handler := &ValidatingHandler{}
	app := func(value *string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant"}}
		if value != nil {
			a.Annotations = map[string]string{oam.AnnotationWorkflowRestart: *value}
		}
		return a
	}
	s := func(v string) *string { return &v }
	cases := []struct {
		name     string
		old, new *string
		create   bool
		wantErr  string
	}{
		{name: "true", new: s("true"), create: true},
		{name: "a timestamp", new: s("2025-01-15T14:30:00Z"), create: true},
		{name: "the minimum interval", new: s("10s"), create: true},
		{name: "a longer interval", new: s("1h"), create: true},
		// On create a short interval is admitted (with a warning,
		// TestWorkflowRestartAnnotationWarnings): a create may be the restore
		// or GitOps replace of an Application stored with it.
		{name: "an interval below the minimum on create", new: s("5s"), create: true},
		{name: "an interval just below the minimum on create", new: s("9.999s"), create: true},
		{name: "a zero interval on create", new: s("0s"), create: true},
		{name: "a negative interval on create", new: s("-30s"), create: true},
		{name: "changing to a zero interval", old: s("1h"), new: s("0s"), wantErr: "at least 10s"},
		{name: "changing to a negative interval", old: s("1h"), new: s("-30s"), wantErr: "at least 10s"},
		{name: "a malformed value", new: s("soon"), create: true},
		{name: "an empty value", new: s(""), create: true},
		{name: "a capitalised True", new: s("True"), create: true},
		{name: "changing to a malformed value", old: s("1h"), new: s("soon")},
		{name: "changing to a short interval", old: s("1h"), new: s("1s"), wantErr: "at least 10s"},
		{name: "adding a short interval", new: s("1s"), wantErr: "at least 10s"},
		{name: "a stored short interval carried forward", old: s("1s"), new: s("1s")},
		{name: "a stored 5s interval carried forward", old: s("5s"), new: s("5s")},
		{name: "removing the annotation", old: s("1s")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var old *v1beta1.Application
			if !tc.create {
				old = app(tc.old)
			}
			errs := handler.ValidateAnnotations(context.Background(), app(tc.new), old)
			if tc.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("got errors %v, want none", errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.wantErr) || !strings.Contains(errs[0].Error(), oam.AnnotationWorkflowRestart) {
				t.Fatalf("got errors %v, want one naming %s and saying %q", errs, oam.AnnotationWorkflowRestart, tc.wantErr)
			}
		})
	}
}

// A malformed app.oam.dev/restart-workflow value is admitted with a warning, when it is new or
// changed, since the controller ignores it, and so is a short interval on create, which the
// controller raises to the minimum; a valid or carried-forward value warns nothing.
func TestWorkflowRestartAnnotationWarnings(t *testing.T) {
	app := func(value *string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant"}}
		if value != nil {
			a.Annotations = map[string]string{oam.AnnotationWorkflowRestart: *value}
		}
		return a
	}
	s := func(v string) *string { return &v }
	cases := []struct {
		name     string
		old, new *string
		create   bool
		warn     bool
		raised   bool
	}{
		{name: "empty on create", new: s(""), create: true, warn: true},
		{name: "True on create", new: s("True"), create: true, warn: true},
		{name: "a non-RFC3339 timestamp on create", new: s("2025-01-15 14:30:00"), create: true, warn: true},
		{name: "unparsable on create", new: s("soon"), create: true, warn: true},
		{name: "changed to malformed", old: s("1h"), new: s("soon"), warn: true},
		{name: "a malformed value carried forward", old: s("soon"), new: s("soon")},
		{name: "a valid interval", new: s("10s"), create: true},
		{name: "a short interval on create (raised, warned)", new: s("5s"), create: true, warn: true, raised: true},
		{name: "a short interval changed on update (refused, not warned)", old: s("1h"), new: s("5s")},
		{name: "a short interval carried forward", old: s("5s"), new: s("5s")},
		{name: "true", new: s("true"), create: true},
		{name: "no annotation", create: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var old *v1beta1.Application
			if !tc.create {
				old = app(tc.old)
			}
			warnings := workflowRestartWarnings(app(tc.new), old)
			if !tc.warn {
				if len(warnings) != 0 {
					t.Fatalf("got warnings %v, want none", warnings)
				}
				return
			}
			if tc.raised {
				if len(warnings) != 1 || !strings.Contains(warnings[0], oam.AnnotationWorkflowRestart) || !strings.Contains(warnings[0], "raises it to 10s") {
					t.Fatalf("got warnings %v, want one naming %s and saying it is raised", warnings, oam.AnnotationWorkflowRestart)
				}
				return
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], oam.AnnotationWorkflowRestart) || !strings.Contains(warnings[0], "ignore") {
				t.Fatalf("got warnings %v, want one naming %s and saying it is ignored", warnings, oam.AnnotationWorkflowRestart)
			}
		})
	}
}

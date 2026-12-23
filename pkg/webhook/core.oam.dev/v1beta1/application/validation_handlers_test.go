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
	"errors"
	"fmt"
	"testing"

	"github.com/form3tech-oss/jwt-go"
	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestConciseSchematicError(t *testing.T) {
	providerErr := errors.New(`addon "fluxcd" version "abc" not found in registries [KubeVela]`)
	err := fmt.Errorf("failed to compile workload: %w", cuex.FunctionCallError{
		Path:  "_render",
		Value: "large CUE provider value",
		Err:   providerErr,
	})

	// The message names the call's path and the provider's own error, and
	// carries none of the call's parameters, so credentials stay out of the
	// admission response.
	got := conciseSchematicError(err)
	assert.Equal(t, `failed to compile workload: function call error for _render: addon "fluxcd" version "abc" not found in registries [KubeVela]`, got)
	assert.NotContains(t, got, "large CUE provider value")

	ordinary := errors.New("ordinary schematic failure")
	assert.Equal(t, ordinary.Error(), conciseSchematicError(ordinary))
}

func TestValidateCreate(t *testing.T) {
	// Disable the definition validation feature for this test
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, false)

	// Enable sharding to skip component validation (since we don't have component definitions in tests)
	oldSharding := sharding.EnableSharding
	sharding.EnableSharding = true
	defer func() { sharding.EnableSharding = oldSharding }()

	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	_ = authv1.AddToScheme(scheme)

	testCases := []struct {
		name               string
		app                *v1beta1.Application
		expectedErrorCount int
		expectedErrorField string
	}{
		{
			name: "valid application",
			app: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
					},
				},
			},
			expectedErrorCount: 0,
		},
		{
			name: "application with both autoUpdate and publishVersion",
			app: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
					Annotations: map[string]string{
						oam.AnnotationAutoUpdate:     "true",
						oam.AnnotationPublishVersion: "v1.0.0",
					},
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
					},
				},
			},
			expectedErrorCount: 1,
			expectedErrorField: "metadata.annotations",
		},
		{
			name: "application with duplicate workflow step names",
			app: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
					},
					Workflow: &v1beta1.Workflow{
						Steps: []wfTypesv1alpha1.WorkflowStep{
							{
								WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
									Name: "step1",
									Type: "deploy",
								},
							},
							{
								WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
									Name: "step1", // Duplicate name
									Type: "deploy",
								},
							},
						},
					},
				},
			},
			expectedErrorCount: 1,
			expectedErrorField: "spec.workflow.steps",
		},
		{
			name: "application with invalid timeout",
			app: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
					},
					Workflow: &v1beta1.Workflow{
						Steps: []wfTypesv1alpha1.WorkflowStep{
							{
								WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
									Name:    "step1",
									Type:    "deploy",
									Timeout: "invalid",
								},
							},
						},
					},
				},
			},
			expectedErrorCount: 1,
			expectedErrorField: "spec.workflow.steps.timeout",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			handler := &ValidatingHandler{
				Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
			}

			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					UserInfo: authenticationv1.UserInfo{
						Username: "test-user",
						Groups:   []string{"test-group"},
					},
				},
			}

			errs, _ := handler.ValidateCreate(context.Background(), tc.app, req)
			assert.Equal(t, tc.expectedErrorCount, len(errs),
				"Expected %d errors, got %d: %v", tc.expectedErrorCount, len(errs), errs)

			if tc.expectedErrorField != "" && len(errs) > 0 {
				assert.Contains(t, errs[0].Field, tc.expectedErrorField,
					"Expected error field to contain %s, got %s", tc.expectedErrorField, errs[0].Field)
			}
		})
	}
}

func TestValidateUpdate(t *testing.T) {
	// Disable the definition validation feature for this test
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, false)

	// Enable sharding to skip component validation (since we don't have component definitions in tests)
	oldSharding := sharding.EnableSharding
	sharding.EnableSharding = true
	defer func() { sharding.EnableSharding = oldSharding }()

	scheme := runtime.NewScheme()
	_ = v1beta1.AddToScheme(scheme)
	_ = authv1.AddToScheme(scheme)

	handler := &ValidatingHandler{
		Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
	}

	oldApp := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-app",
			Namespace: "default",
		},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{
				{
					Name: "comp1",
					Type: "webservice",
				},
			},
		},
	}

	testCases := []struct {
		name               string
		newApp             *v1beta1.Application
		expectedErrorCount int
	}{
		{
			name: "valid update",
			newApp: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
						{
							Name: "comp2",
							Type: "worker",
						},
					},
				},
			},
			expectedErrorCount: 0,
		},
		{
			name: "update with invalid annotations",
			newApp: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-app",
					Namespace: "default",
					Annotations: map[string]string{
						oam.AnnotationAutoUpdate:     "true",
						oam.AnnotationPublishVersion: "v1.0.0",
					},
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{
						{
							Name: "comp1",
							Type: "webservice",
						},
					},
				},
			},
			expectedErrorCount: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					UserInfo: authenticationv1.UserInfo{
						Username: "test-user",
						Groups:   []string{"test-group"},
					},
				},
			}

			errs, _ := handler.ValidateUpdate(context.Background(), tc.newApp, oldApp, req)
			assert.Equal(t, tc.expectedErrorCount, len(errs),
				"Expected %d errors, got %d: %v", tc.expectedErrorCount, len(errs), errs)
		})
	}
}

func TestValidateTimeout(t *testing.T) {
	handler := &ValidatingHandler{}

	testCases := []struct {
		name          string
		timeout       string
		expectedError bool
	}{
		{
			name:          "valid duration - seconds",
			timeout:       "30s",
			expectedError: false,
		},
		{
			name:          "valid duration - minutes",
			timeout:       "5m",
			expectedError: false,
		},
		{
			name:          "valid duration - hours",
			timeout:       "2h",
			expectedError: false,
		},
		{
			name:          "valid duration - complex",
			timeout:       "1h30m45s",
			expectedError: false,
		},
		{
			name:          "invalid duration",
			timeout:       "invalid",
			expectedError: true,
		},
		{
			name:          "invalid duration - missing unit",
			timeout:       "30",
			expectedError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			errs := handler.ValidateTimeout(field.NewPath("timeout"), "test-step", tc.timeout)
			if tc.expectedError {
				assert.NotEmpty(t, errs, "Expected validation error for timeout %s", tc.timeout)
			} else {
				assert.Empty(t, errs, "Expected no validation error for timeout %s", tc.timeout)
			}
		})
	}
}

func TestValidateAnnotations(t *testing.T) {
	handler := &ValidatingHandler{controllerUsername: "system:serviceaccount:vela-system:kubevela-vela-core"}

	testCases := []struct {
		name               string
		annotations        map[string]string
		oldAnnotations     map[string]string
		labels             map[string]string
		username           string
		expectedErrorCount int
	}{
		{
			name:               "no annotations",
			annotations:        nil,
			expectedErrorCount: 0,
		},
		{
			name: "only autoUpdate",
			annotations: map[string]string{
				oam.AnnotationAutoUpdate: "true",
			},
			expectedErrorCount: 0,
		},
		{
			name: "only publishVersion",
			annotations: map[string]string{
				oam.AnnotationPublishVersion: "v1.0.0",
			},
			expectedErrorCount: 0,
		},
		{
			name: "both autoUpdate and publishVersion",
			annotations: map[string]string{
				oam.AnnotationAutoUpdate:     "true",
				oam.AnnotationPublishVersion: "v1.0.0",
			},
			expectedErrorCount: 1,
		},
		{
			name: "autoUpdate false with publishVersion",
			annotations: map[string]string{
				oam.AnnotationAutoUpdate:     "false",
				oam.AnnotationPublishVersion: "v1.0.0",
			},
			expectedErrorCount: 0,
		},
		{
			name: "autoUpdate true with empty publishVersion",
			annotations: map[string]string{
				oam.AnnotationAutoUpdate:     "true",
				oam.AnnotationPublishVersion: "",
			},
			expectedErrorCount: 0,
		},
		{
			name: "install-namespace set by a user is refused",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "kube-system",
			},
			username:           "alice",
			expectedErrorCount: 1,
		},
		{
			name: "install-namespace set by vela-core for the Application that dispatched it is allowed",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			labels:             map[string]string{oam.LabelAppName: "installer", oam.LabelAppNamespace: "team-a"},
			username:           "system:serviceaccount:vela-system:kubevela-vela-core",
			expectedErrorCount: 0,
		},
		{
			name: "install-namespace naming another namespace than its dispatcher's is refused, even from vela-core",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "kube-system",
			},
			labels:             map[string]string{oam.LabelAppName: "nested", oam.LabelAppNamespace: "team-a"},
			username:           "system:serviceaccount:vela-system:kubevela-vela-core",
			expectedErrorCount: 1,
		},
		{
			name: "install-namespace from vela-core with no dispatching Application recorded is refused",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			username:           "system:serviceaccount:vela-system:kubevela-vela-core",
			expectedErrorCount: 1,
		},
		{
			name: "install-namespace set with no requester identity at all is refused",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "kube-system",
			},
			expectedErrorCount: 1,
		},
		{
			name: "install-namespace carried forward unchanged on update is allowed, whoever makes the write",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			oldAnnotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			username:           "alice",
			expectedErrorCount: 0,
		},
		{
			name: "install-namespace changed on update by a non-controller identity is refused",
			annotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "kube-system",
			},
			oldAnnotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			username:           "alice",
			expectedErrorCount: 1,
		},
		{
			name:        "install-namespace removed on update by a non-controller identity is refused",
			annotations: nil,
			oldAnnotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			username:           "alice",
			expectedErrorCount: 1,
		},
		{
			name:        "install-namespace removed on update by vela-core, falling back to the dispatcher's namespace, is allowed",
			annotations: nil,
			oldAnnotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			labels:             map[string]string{oam.LabelAppName: "installer", oam.LabelAppNamespace: "default"},
			username:           "system:serviceaccount:vela-system:kubevela-vela-core",
			expectedErrorCount: 0,
		},
		{
			name:        "install-namespace removed by vela-core so crates fall back to a namespace other than the dispatcher's is refused",
			annotations: nil,
			oldAnnotations: map[string]string{
				oam.AnnotationCrateInstallNamespace: "team-a",
			},
			labels:             map[string]string{oam.LabelAppName: "installer", oam.LabelAppNamespace: "team-a"},
			username:           "system:serviceaccount:vela-system:kubevela-vela-core",
			expectedErrorCount: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-app",
					Namespace:   "default",
					Annotations: tc.annotations,
					Labels:      tc.labels,
				},
			}
			var oldApp *v1beta1.Application
			if tc.oldAnnotations != nil {
				oldApp = &v1beta1.Application{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-app", Namespace: "default", Annotations: tc.oldAnnotations,
					},
				}
			}
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				UserInfo: authenticationv1.UserInfo{Username: tc.username},
			}}

			errs := handler.ValidateAnnotations(context.Background(), app, oldApp, req)
			assert.Equal(t, tc.expectedErrorCount, len(errs),
				"Expected %d errors, got %d: %v", tc.expectedErrorCount, len(errs), errs)
		})
	}

	// An addon's owned Application lives in vela-system and carries the installing Application's
	// namespace; the crate Applications it dispatches carry the same value on down the chain.
	t.Run("install-namespace passed on by a dispatcher that carries the same value", func(t *testing.T) {
		scheme := runtime.NewScheme()
		require.NoError(t, v1beta1.AddToScheme(scheme))
		addonApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
			Name: "addon-kit", Namespace: "vela-system",
			Annotations: map[string]string{oam.AnnotationCrateInstallNamespace: "team-a"},
		}}
		plainApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: "vela-system"}}
		chained := &ValidatingHandler{
			controllerUsername: "system:serviceaccount:vela-system:kubevela-vela-core",
			Client:             fake.NewClientBuilder().WithScheme(scheme).WithObjects(addonApp, plainApp).Build(),
		}
		crate := func(value, dispatcher string) *v1beta1.Application {
			return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
				Name: "crate-kit", Namespace: "vela-system",
				Annotations: map[string]string{oam.AnnotationCrateInstallNamespace: value},
				Labels:      map[string]string{oam.LabelAppName: dispatcher, oam.LabelAppNamespace: "vela-system"},
			}}
		}
		controller := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UserInfo: authenticationv1.UserInfo{Username: "system:serviceaccount:vela-system:kubevela-vela-core"}}}
		user := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UserInfo: authenticationv1.UserInfo{Username: "alice"}}}

		assert.Empty(t, chained.ValidateAnnotations(context.Background(), crate("team-a", "addon-kit"), nil, controller))
		assert.Len(t, chained.ValidateAnnotations(context.Background(), crate("kube-system", "addon-kit"), nil, controller), 1,
			"a value other than the dispatcher's")
		assert.Len(t, chained.ValidateAnnotations(context.Background(), crate("team-a", "plain"), nil, controller), 1,
			"a dispatcher without the annotation")
		assert.Len(t, chained.ValidateAnnotations(context.Background(), crate("team-a", "gone"), nil, controller), 1,
			"a dispatcher that does not exist")
		assert.Len(t, chained.ValidateAnnotations(context.Background(), crate("team-a", "addon-kit"), nil, user), 1,
			"a write that is not the controller's")
		assert.Len(t, chained.ValidateAnnotations(context.Background(), crate("", "gone"), nil, controller), 1,
			"an empty value with no dispatcher to vouch for it")
	})

	t.Run("install-namespace is always refused when vela-core's own identity could not be resolved", func(t *testing.T) {
		unresolvedHandler := &ValidatingHandler{}
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-app", Namespace: "default",
				Annotations: map[string]string{oam.AnnotationCrateInstallNamespace: "kube-system"},
			},
		}
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UserInfo: authenticationv1.UserInfo{Username: "system:serviceaccount:vela-system:kubevela-vela-core"},
		}}
		errs := unresolvedHandler.ValidateAnnotations(context.Background(), app, nil, req)
		assert.Len(t, errs, 1, "a username that happens to match is not enough on its own; the handler must have a resolved controllerUsername to trust against")
	})
}

func TestResolveControllerUsername(t *testing.T) {
	t.Run("a bearer token's sub claim resolves the username", func(t *testing.T) {
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "system:serviceaccount:vela-system:kubevela-vela-core",
		})
		tokenStr, err := token.SignedString([]byte("secret"))
		require.NoError(t, err)

		got := resolveControllerUsername(&rest.Config{BearerToken: tokenStr})
		assert.Equal(t, "system:serviceaccount:vela-system:kubevela-vela-core", got)
	})

	t.Run("a config with neither a bearer token nor a client cert resolves to empty", func(t *testing.T) {
		got := resolveControllerUsername(&rest.Config{})
		assert.Equal(t, "", got)
	})
}

/*
Copyright 2021 The KubeVela Authors.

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
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	errors2 "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/sources"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

func TestParsePolicies(t *testing.T) {
	overrideCompDef := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: "vela-system"},
		Spec:       v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{Type: "Deployment"}},
	}
	customPolicyDef := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-policy", Namespace: "vela-system"},
		Spec: v1beta1.PolicyDefinitionSpec{
			Schematic: &common.Schematic{
				CUE: &common.CUE{Template: "parameter: {name: string}"},
			},
		},
	}
	schemes := runtime.NewScheme()
	v1beta1.AddToScheme(schemes)

	testcases := []struct {
		name           string
		appfile        *Appfile
		client         client.Client
		wantErrContain string
		assertFunc     func(*testing.T, *Appfile)
	}{
		{
			name: "policy with nil properties",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Policies: []v1beta1.AppPolicy{
							{
								Name:       "gc-policy",
								Type:       v1alpha1.GarbageCollectPolicyType,
								Properties: nil,
							},
						},
					},
				},
			},
			client:         fake.NewClientBuilder().WithScheme(schemes).Build(),
			wantErrContain: "must not have empty properties",
		},
		{
			name: "debug policy",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Policies: []v1beta1.AppPolicy{
							{
								Name: "debug-policy",
								Type: v1alpha1.DebugPolicyType,
							},
						},
					},
				},
			},
			client: fake.NewClientBuilder().WithScheme(schemes).Build(),
			assertFunc: func(t *testing.T, af *Appfile) {
				assert.True(t, af.Debug)
			},
		},
		{
			name: "override policy fails to get definition",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Components: []common.ApplicationComponent{
							{
								Name: "comp1",
								Type: "webservice",
							},
						},
						Policies: []v1beta1.AppPolicy{
							{
								Name: "override-policy",
								Type: v1alpha1.OverridePolicyType,
								Properties: util.Object2RawExtension(v1alpha1.OverridePolicySpec{
									Components: []v1alpha1.EnvComponentPatch{
										{
											Name: "comp1",
											Type: "webservice",
										},
									},
								}),
							},
						},
					},
				},
				RelatedComponentDefinitions: make(map[string]*v1beta1.ComponentDefinition),
				RelatedTraitDefinitions:     make(map[string]*v1beta1.TraitDefinition),
			},
			client: &test.MockClient{
				MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
					return fmt.Errorf("get definition error")
				},
				MockList: test.NewMockListFn(nil),
			},
			wantErrContain: "get definition error",
		},
		{
			name: "override policy success",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Components: []common.ApplicationComponent{
							{
								Name: "comp1",
								Type: "webservice",
							},
						},
						Policies: []v1beta1.AppPolicy{
							{
								Name: "override-policy",
								Type: v1alpha1.OverridePolicyType,
								Properties: util.Object2RawExtension(v1alpha1.OverridePolicySpec{
									Components: []v1alpha1.EnvComponentPatch{
										{
											Name: "comp1",
											Type: "webservice",
										},
									},
								}),
							},
						},
					},
				},
				RelatedComponentDefinitions: make(map[string]*v1beta1.ComponentDefinition),
				RelatedTraitDefinitions:     make(map[string]*v1beta1.TraitDefinition),
			},
			client: fake.NewClientBuilder().WithScheme(schemes).WithObjects(overrideCompDef).Build(),
			assertFunc: func(t *testing.T, af *Appfile) {
				assert.Contains(t, af.RelatedComponentDefinitions, "webservice")
			},
		},
		{
			name: "custom policy definition not found",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Policies: []v1beta1.AppPolicy{
							{
								Name:       "my-policy",
								Type:       "custom-policy",
								Properties: util.Object2RawExtension(map[string]string{"name": "test"}),
							},
						},
					},
				},
			},
			client: &test.MockClient{
				MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
					if _, ok := obj.(*v1beta1.PolicyDefinition); ok {
						return errors2.NewNotFound(v1beta1.Resource("policydefinition"), "custom-policy")
					}
					return nil
				},
				// Type resolution searches by crate label when a bare name is not a
				// legacy definition, so the mock has to answer List as well as Get.
				MockList: test.NewMockListFn(nil),
			},
			wantErrContain: "fetch component/policy type of my-policy",
		},
		{
			name: "custom policy success",
			appfile: &Appfile{
				app: &v1beta1.Application{
					Spec: v1beta1.ApplicationSpec{
						Policies: []v1beta1.AppPolicy{
							{
								Name:       "my-policy",
								Type:       "custom-policy",
								Properties: util.Object2RawExtension(map[string]string{"name": "test"}),
							},
						},
					},
				},
			},
			client: fake.NewClientBuilder().WithScheme(schemes).WithObjects(customPolicyDef).Build(),
			assertFunc: func(t *testing.T, af *Appfile) {
				assert.Equal(t, 1, len(af.ParsedPolicies))
				assert.Equal(t, "my-policy", af.ParsedPolicies[0].Name)
				assert.Equal(t, "custom-policy", af.ParsedPolicies[0].Type)
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewApplicationParser(tc.client)
			// This function is tested separated, mock it for parsePolicies
			if tc.appfile.app != nil {
				tc.appfile.Policies = tc.appfile.app.Spec.Policies
			}
			err := p.parsePolicies(context.Background(), tc.appfile)

			if tc.wantErrContain != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrContain)
			} else {
				assert.NoError(t, err)
				if tc.assertFunc != nil {
					tc.assertFunc(t, tc.appfile)
				}
			}
		})
	}
}

var expectedExceptApp = &Appfile{
	Name: "application-sample",
	ParsedComponents: []*Component{
		{
			Name: "myweb",
			Type: "worker",
			Params: map[string]interface{}{
				"image": "busybox",
				"cmd":   []interface{}{"sleep", "1000"},
			},
			FullTemplate: &Template{
				TemplateStr: `
      output: {
        apiVersion: "apps/v1"
      	kind:       "Deployment"
      	spec: {
      		selector: matchLabels: {
      			"app.oam.dev/component": context.name
      		}
      
      		template: {
      			metadata: labels: {
      				"app.oam.dev/component": context.name
      			}
      
      			spec: {
      				containers: [{
      					name:  context.name
      					image: parameter.image
      
      					if parameter["cmd"] != _|_ {
      						command: parameter.cmd
      					}
      				}]
      			}
      		}
      
      			selector:
      				matchLabels:
      					"app.oam.dev/component": context.name
      		}
      }
      
      parameter: {
      	// +usage=Which image would you like to use for your service
      	// +short=i
      	image: string
      
      	cmd?: [...string]
      }`,
			},
		},
	},
	WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{
		{
			WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
				Name: "suspend",
				Type: "suspend",
			},
		},
	},
}

const componentDefinition = `
apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: worker
  annotations:
    definition.oam.dev/description: "Long-running scalable backend worker without network endpoint"
spec:
  workload:
    definition:
      apiVersion: apps/v1
      kind: Deployment
  extension:
    template: |
      output: {
      	apiVersion: "apps/v1"
      	kind:       "Deployment"
      	spec: {
      		selector: matchLabels: {
      			"app.oam.dev/component": context.name
      		}

      		template: {
      			metadata: labels: {
      				"app.oam.dev/component": context.name
      			}

      			spec: {
      				containers: [{
      					name:  context.name
      					image: parameter.image

      					if parameter["cmd"] != _|_ {
      						command: parameter.cmd
      					}
      				}]
      			}
      		}

      		selector:
      			matchLabels:
      				"app.oam.dev/component": context.name
      		}
      }

      parameter: {
      	// +usage=Which image would you like to use for your service
      	// +short=i
      	image: string

      	cmd?: [...string]
      }`

const policyDefinition = `
# Code generated by KubeVela templates. DO NOT EDIT. Please edit the original cue file.
# Definition source cue file: vela-templates/definitions/internal/topology.cue
apiVersion: core.oam.dev/v1beta1
kind: PolicyDefinition
metadata:
  annotations:
    definition.oam.dev/description: Determining the destination where components should be deployed to.
  name: topology
  namespace: {{ include "systemDefinitionNamespace" . }}
spec:
  schematic:
    cue:
      template: |
        parameter: {
        	// +usage=Specify the names of the clusters to select.
        	cluster?: [...string]
        	// +usage=Specify the label selector for clusters
        	clusterLabelSelector?: [string]: string
        	// +usage=Deprecated: Use clusterLabelSelector instead.
        	clusterSelector?: [string]: string
        	// +usage=Specify the target namespace to deploy in the selected clusters, default inherit the original namespace.
        	namespace?: string
        }
`

const appfileYaml = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: application-sample
  namespace: default
spec:
  components:
    - name: myweb
      type: worker
      properties:
        image: "busybox"
        cmd:
        - sleep
        - "1000"
  workflow:
    steps:
    - name: "suspend"
      type: "suspend" 
`

const appfileYaml2 = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: application-sample
  namespace: default
spec:
  components:
    - name: myweb
      type: worker-notexist
      properties:
        image: "busybox"
`

const appfileYamlEmptyPolicy = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: application-sample
  namespace: default
spec:
  components: []
  policies:
    - type: garbage-collect
      name: somename
      properties:
`

func TestApplicationParser(t *testing.T) {
	t.Run("Test parse an application", func(t *testing.T) {
		o := v1beta1.Application{}
		err := yaml.Unmarshal([]byte(appfileYaml), &o)
		assert.NoError(t, err)

		// Create a mock client
		tclient := test.MockClient{
			MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
				if strings.Contains(key.Name, "notexist") {
					return &errors2.StatusError{ErrStatus: metav1.Status{Reason: "NotFound", Message: "not found"}}
				}
				switch o := obj.(type) {
				case *v1beta1.ComponentDefinition:
					wd, err := util.UnMarshalStringToComponentDefinition(componentDefinition)
					if err != nil {
						return err
					}
					*o = *wd
				case *v1beta1.PolicyDefinition:
					ppd, err := util.UnMarshalStringToPolicyDefinition(policyDefinition)
					if err != nil {
						return err
					}
					*o = *ppd
				}
				return nil
			},
			MockList: test.NewMockListFn(nil),
		}

		appfile, err := NewApplicationParser(&tclient).GenerateAppFile(context.TODO(), &o)
		assert.NoError(t, err)
		assert.True(t, equal(expectedExceptApp, appfile))

		notfound := v1beta1.Application{}
		err = yaml.Unmarshal([]byte(appfileYaml2), &notfound)
		assert.NoError(t, err)
		_, err = NewApplicationParser(&tclient).GenerateAppFile(context.TODO(), &notfound)
		assert.Error(t, err)

		t.Log("app with empty policy")
		emptyPolicy := v1beta1.Application{}
		err = yaml.Unmarshal([]byte(appfileYamlEmptyPolicy), &emptyPolicy)
		assert.NoError(t, err)
		_, err = NewApplicationParser(&tclient).GenerateAppFile(context.TODO(), &emptyPolicy)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "have empty properties")
	})
}

func equal(af, dest *Appfile) bool {
	if af.Name != dest.Name || len(af.ParsedComponents) != len(dest.ParsedComponents) {
		return false
	}
	for i, wd := range af.ParsedComponents {
		destWd := dest.ParsedComponents[i]
		if wd.Name != destWd.Name || len(wd.Traits) != len(destWd.Traits) {
			return false
		}
		if !reflect.DeepEqual(wd.Params, destWd.Params) {
			fmt.Printf("%#v | %#v\n", wd.Params, destWd.Params)
			return false
		}
		for j, td := range wd.Traits {
			destTd := destWd.Traits[j]
			if td.Name != destTd.Name {
				fmt.Printf("td:%s dest%s", td.Name, destTd.Name)
				return false
			}
			if !reflect.DeepEqual(td.Params, destTd.Params) {
				fmt.Printf("%#v | %#v\n", td.Params, destTd.Params)
				return false
			}
		}
	}
	return true
}

func TestApplicationParserWithLegacyRevision(t *testing.T) {
	var app v1beta1.Application
	var apprev v1beta1.ApplicationRevision
	var wsd v1beta1.WorkflowStepDefinition
	var expectedExceptAppfile *Appfile
	var mockClient test.MockClient

	// prepare WorkflowStepDefinition
	assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/wsd.yaml", &wsd))

	// prepare verify data
	expectedExceptAppfile = &Appfile{
		Name: "backport-1-2-test-demo",
		ParsedComponents: []*Component{
			{
				Name: "backport-1-2-test-demo",
				Type: "webservice",
				Params: map[string]interface{}{
					"image": "nginx",
				},
				FullTemplate: &Template{
					TemplateStr: `
      output: {
        apiVersion: "apps/v1"
      	kind:       "Deployment"
      	spec: {
      		selector: matchLabels: {
      			"app.oam.dev/component": context.name
      		}
      
      		template: {
      			metadata: labels: {
      				"app.oam.dev/component": context.name
      			}
      
      			spec: {
      				containers: [{
      					name:  context.name
      					image: parameter.image
      
      					if parameter["cmd"] != _|_ {
      						command: parameter.cmd
      					}
      				}]
      			}
      		}
      
      			selector:
      				matchLabels:
      					"app.oam.dev/component": context.name
      		}
      }
      
      parameter: {
      	// +usage=Which image would you like to use for your service
      	// +short=i
      	image: string
      
      	cmd?: [...string]
      }`,
				},
				Traits: []*Trait{
					{
						Name: "scaler",
						Params: map[string]interface{}{
							"replicas": float64(1),
						},
						Template: `
parameter: {
	// +usage=Specify the number of workload
	replicas: *1 | int
}
// +patchStrategy=retainKeys
patch: spec: replicas: parameter.replicas

`,
					},
				},
			},
		},
		WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{
			{
				WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
					Name: "apply",
					Type: "apply-application",
				},
			},
		},
	}

	// Create mock client
	mockClient = test.MockClient{
		MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
			if strings.Contains(key.Name, "unknown") {
				return &errors2.StatusError{ErrStatus: metav1.Status{Reason: "NotFound", Message: "not found"}}
			}
			switch o := obj.(type) {
			case *v1beta1.ComponentDefinition:
				wd, err := util.UnMarshalStringToComponentDefinition(componentDefinition)
				if err != nil {
					return err
				}
				*o = *wd
			case *v1beta1.WorkflowStepDefinition:
				*o = wsd
			case *v1beta1.ApplicationRevision:
				*o = apprev
			default:
				// skip
			}
			return nil
		},
		MockList: test.NewMockListFn(nil),
	}

	t.Run("with apply-application workflowStep", func(t *testing.T) {
		// prepare application
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/app.yaml", &app))
		// prepare application revision
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/apprev1.yaml", &apprev))

		t.Run("Test we can parse an application revision to an appFile 1", func(t *testing.T) {

			appfile, err := NewApplicationParser(&mockClient).GenerateAppFile(context.TODO(), &app)
			assert.NoError(t, err)
			assert.True(t, equal(expectedExceptAppfile, appfile))
			assert.True(t, len(appfile.WorkflowSteps) > 0 &&
				len(appfile.RelatedWorkflowStepDefinitions) == len(appfile.AppRevision.Spec.WorkflowStepDefinitions))

			assert.True(t, len(appfile.WorkflowSteps) > 0 && func() bool {
				this := appfile.RelatedWorkflowStepDefinitions
				that := appfile.AppRevision.Spec.WorkflowStepDefinitions
				for i, w := range this {
					thatW := that[i]
					if !reflect.DeepEqual(w, thatW) {
						return false
					}
				}
				return true
			}())
		})
	})

	t.Run("with apply-application and apply-component build-in workflowStep", func(t *testing.T) {
		// prepare application
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/app.yaml", &app))
		// prepare application revision
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/apprev2.yaml", &apprev))

		t.Run("Test we can parse an application revision to an appFile 2", func(t *testing.T) {

			appfile, err := NewApplicationParser(&mockClient).GenerateAppFile(context.TODO(), &app)
			assert.NoError(t, err)
			assert.True(t, equal(expectedExceptAppfile, appfile))
			assert.True(t, len(appfile.WorkflowSteps) > 0 &&
				len(appfile.RelatedWorkflowStepDefinitions) == len(appfile.AppRevision.Spec.WorkflowStepDefinitions))

			assert.True(t, len(appfile.WorkflowSteps) > 0 && func() bool {
				this := appfile.RelatedWorkflowStepDefinitions
				that := appfile.AppRevision.Spec.WorkflowStepDefinitions
				for i, w := range this {
					thatW := that[i]
					if !reflect.DeepEqual(w, thatW) {
						fmt.Printf("appfile wsd:%s apprev wsd%s", (*w).Name, thatW.Name)
						return false
					}
				}
				return true
			}())
		})
	})

	t.Run("with unknown workflowStep", func(t *testing.T) {
		// prepare application
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/app.yaml", &app))
		// prepare application revision
		assert.NoError(t, common2.ReadYamlToObject("testdata/backport-1-2/apprev3.yaml", &apprev))

		t.Run("Test we can parse an application revision to an appFile 3", func(t *testing.T) {

			_, err := NewApplicationParser(&mockClient).GenerateAppFile(context.TODO(), &app)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "failed to get workflow step definition apply-application-unknown: not found")
			assert.Contains(t, err.Error(), "failed to parseWorkflowStepsForLegacyRevision")
		})
	})
}

func TestParser_parseTraits(t *testing.T) {
	type args struct {
		workload *Component
		comp     common.ApplicationComponent
	}
	tests := []struct {
		name                 string
		args                 args
		wantErr              assert.ErrorAssertionFunc
		mockTemplateLoaderFn TemplateLoaderFn
		validateFunc         func(w *Component) bool
	}{
		{
			name: "test empty traits",
			args: args{
				comp: common.ApplicationComponent{},
			},
			wantErr: assert.NoError,
		},
		{
			name: "test parse trait properties error",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type: "expose",
							Properties: &runtime.RawExtension{
								Raw: []byte("invalid properties"),
							},
						},
					},
				},
			},
			wantErr: assert.Error,
		},
		{
			name: "test parse trait error",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type: "expose",
							Properties: &runtime.RawExtension{
								Raw: []byte(`{"unsupported": "{\"key\":\"value\"}"}`),
							},
						},
					},
				},
			},
			mockTemplateLoaderFn: func(context.Context, client.Client, string, types.CapType, map[string]string) (*Template, error) {
				return nil, fmt.Errorf("unsupported key not found")
			},
			wantErr: assert.Error,
		},
		{
			name: "test parse trait success",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type: "expose",
							Properties: &runtime.RawExtension{
								Raw: []byte(`{"annotation": "{\"key\":\"value\"}"}`),
							},
						},
					},
				},
				workload: &Component{},
			},
			wantErr: assert.NoError,
			mockTemplateLoaderFn: func(ctx context.Context, reader client.Client, s string, capType types.CapType, annotations map[string]string) (*Template, error) {
				return &Template{
					TemplateStr:        "template",
					CapabilityCategory: "network",
					Health:             "true",
					CustomStatus:       "healthy",
				}, nil
			},
			validateFunc: func(w *Component) bool {
				return w != nil && len(w.Traits) != 0 && w.Traits[0].Name == "expose" && w.Traits[0].Template == "template"
			},
		},
	}

	p := NewApplicationParser(nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p.tmplLoader = tt.mockTemplateLoaderFn
			annotations := make(map[string]string)
			err := p.parseTraits(context.Background(), tt.args.workload, tt.args.comp, annotations)
			tt.wantErr(t, err, fmt.Sprintf("parseTraits(%v, %v)", tt.args.workload, tt.args.comp))
			if tt.validateFunc != nil {
				assert.True(t, tt.validateFunc(tt.args.workload))
			}
		})
	}
}

func TestParser_parseTraitsFromRevision(t *testing.T) {
	type args struct {
		comp     common.ApplicationComponent
		appRev   *v1beta1.ApplicationRevision
		workload *Component
	}
	tests := []struct {
		name         string
		args         args
		validateFunc func(w *Component) bool
		wantErr      assert.ErrorAssertionFunc
	}{
		{
			name: "test empty traits",
			args: args{
				comp: common.ApplicationComponent{},
			},
			wantErr: assert.NoError,
		},
		{
			name: "test parse traits properties error",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type:       "expose",
							Properties: &runtime.RawExtension{Raw: []byte("invalid")},
						},
					},
				},
				workload: &Component{},
			},
			wantErr: assert.Error,
		},
		{
			name: "test parse traits from revision failed",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type:       "expose",
							Properties: &runtime.RawExtension{Raw: []byte(`{"appRevisionName": "appRevName"}`)},
						},
					},
				},
				appRev: &v1beta1.ApplicationRevision{
					Spec: v1beta1.ApplicationRevisionSpec{
						ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
							TraitDefinitions: map[string]*v1beta1.TraitDefinition{},
						},
					},
				},
				workload: &Component{},
			},
			wantErr: assert.Error,
		},
		{
			name: "test parse traits from revision success",
			args: args{
				comp: common.ApplicationComponent{
					Traits: []common.ApplicationTrait{
						{
							Type:       "expose",
							Properties: &runtime.RawExtension{Raw: []byte(`{"appRevisionName": "appRevName"}`)},
						},
					},
				},
				appRev: &v1beta1.ApplicationRevision{
					Spec: v1beta1.ApplicationRevisionSpec{
						ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
							TraitDefinitions: map[string]*v1beta1.TraitDefinition{
								"expose": {
									Spec: v1beta1.TraitDefinitionSpec{
										RevisionEnabled:    true,
										AppliesToWorkloads: []string{"*"},
									},
								},
							},
						},
					},
				},
				workload: &Component{},
			},
			wantErr: assert.NoError,
			validateFunc: func(w *Component) bool {
				return w != nil && len(w.Traits) == 1 && w.Traits[0].Name == "expose"
			},
		},
	}
	p := NewApplicationParser(fake.NewClientBuilder().Build())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.wantErr(t, p.parseTraitsFromRevision(tt.args.comp, tt.args.appRev, tt.args.workload), fmt.Sprintf("parseTraitsFromRevision(%v, %v, %v)", tt.args.comp, tt.args.appRev, tt.args.workload))
			if tt.validateFunc != nil {
				assert.True(t, tt.validateFunc(tt.args.workload))
			}
		})
	}
}

func TestParseComponentFromRevisionAndClient(t *testing.T) {
	compDef := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload:  common.WorkloadTypeDescriptor{Type: "Deployment"},
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {image: string}"}},
		},
	}
	traitDef := &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: "vela-system"},
		Spec: v1beta1.TraitDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {replicas: int}"}},
		},
	}

	appComp := common.ApplicationComponent{
		Name:       "my-comp",
		Type:       "webservice",
		Properties: util.Object2RawExtension(map[string]string{"image": "nginx"}),
		Traits: []common.ApplicationTrait{
			{
				Type:       "scaler",
				Properties: util.Object2RawExtension(map[string]int{"replicas": 2}),
			},
		},
	}

	schemes := runtime.NewScheme()
	v1beta1.AddToScheme(schemes)

	tests := []struct {
		name       string
		appRev     *v1beta1.ApplicationRevision
		client     client.Client
		wantErr    bool
		assertFunc func(*testing.T, *Component)
	}{
		{
			name: "component and trait found in revision",
			appRev: &v1beta1.ApplicationRevision{
				Spec: v1beta1.ApplicationRevisionSpec{
					ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
						ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"webservice": compDef},
						TraitDefinitions:     map[string]*v1beta1.TraitDefinition{"scaler": traitDef},
					},
				},
			},
			client:  fake.NewClientBuilder().WithScheme(schemes).Build(),
			wantErr: false,
			assertFunc: func(t *testing.T, c *Component) {
				assert.NotNil(t, c)
				assert.Equal(t, "my-comp", c.Name)
				assert.Equal(t, "webservice", c.Type)
				assert.Equal(t, 1, len(c.Traits))
				assert.Equal(t, "scaler", c.Traits[0].Name)
			},
		},
		{
			name: "component not in revision, but in cluster",
			appRev: &v1beta1.ApplicationRevision{
				Spec: v1beta1.ApplicationRevisionSpec{
					ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
						TraitDefinitions: map[string]*v1beta1.TraitDefinition{"scaler": traitDef},
					},
				},
			},
			client:  fake.NewClientBuilder().WithScheme(schemes).WithObjects(compDef).Build(),
			wantErr: false,
			assertFunc: func(t *testing.T, c *Component) {
				assert.NotNil(t, c)
				assert.Equal(t, "webservice", c.Type)
				assert.Equal(t, 1, len(c.Traits))
				assert.Equal(t, "scaler", c.Traits[0].Name)
			},
		},
		{
			name: "trait not in revision, but in cluster",
			appRev: &v1beta1.ApplicationRevision{
				Spec: v1beta1.ApplicationRevisionSpec{
					ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
						ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"webservice": compDef},
					},
				},
			},
			client:  fake.NewClientBuilder().WithScheme(schemes).WithObjects(traitDef).Build(),
			wantErr: false,
			assertFunc: func(t *testing.T, c *Component) {
				assert.NotNil(t, c)
				assert.Equal(t, "webservice", c.Type)
				assert.Equal(t, 1, len(c.Traits))
				assert.Equal(t, "scaler", c.Traits[0].Name)
			},
		},
		{
			name:    "component and trait not in revision, but in cluster",
			appRev:  &v1beta1.ApplicationRevision{},
			client:  fake.NewClientBuilder().WithScheme(schemes).WithObjects(compDef, traitDef).Build(),
			wantErr: false,
			assertFunc: func(t *testing.T, c *Component) {
				assert.NotNil(t, c)
				assert.Equal(t, "webservice", c.Type)
				assert.Equal(t, 1, len(c.Traits))
				assert.Equal(t, "scaler", c.Traits[0].Name)
			},
		},
		{
			name:    "component not found anywhere",
			appRev:  &v1beta1.ApplicationRevision{},
			client:  fake.NewClientBuilder().WithScheme(schemes).Build(),
			wantErr: true,
		},
		{
			name: "trait not found anywhere",
			appRev: &v1beta1.ApplicationRevision{
				Spec: v1beta1.ApplicationRevisionSpec{
					ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
						ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"webservice": compDef},
					},
				},
			},
			client:  fake.NewClientBuilder().WithScheme(schemes).Build(),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewApplicationParser(tt.client)
			comp, err := p.ParseComponentFromRevisionAndClient(context.Background(), appComp, tt.appRev)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				if tt.assertFunc != nil {
					tt.assertFunc(t, comp)
				}
			}
		})
	}
}

// TestValidateExpressionSurfaces covers the render-time backstop.
//
// The admission webhook rejects reading a source on a surface that cannot
// resolve one, but admission can be disabled (--use-webhook=false). Unlike the
// other source checks, skipping this one fails silently: the read never reaches
// a resolver, so the expression's own text survives into the consumer rather
// than erroring.
func TestValidateExpressionSurfaces(t *testing.T) {
	raw := func(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }
	step := func(name string, props *runtime.RawExtension) wfTypesv1alpha1.WorkflowStep {
		return wfTypesv1alpha1.WorkflowStep{
			WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: name, Type: "notification", Properties: props},
		}
	}

	cases := []struct {
		name    string
		af      *Appfile
		wantErr string
	}{
		{
			name: "policy reading a source is rejected",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "override-image", Type: "override", Properties: raw(`{"image":"$(source.img.image)"}`)},
			}},
			wantErr: `"source" cannot be read here`,
		},
		{
			// The workflow resolves a step's sources when the step runs.
			name: "workflow step reading a source is accepted",
			af:   &Appfile{WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{step("notify", raw(`{"url":"$(source.cfg.webhook)"}`))}},
		},
		{
			name: "sub-step reading a source is accepted",
			af: &Appfile{WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{{
				WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group"},
				SubSteps: []wfTypesv1alpha1.WorkflowStepBase{
					{Name: "inner", Type: "notification", Properties: raw(`{"url":"$(source.cfg.webhook)"}`)},
				},
			}}},
		},
		{
			// An expression is valid at any depth, so the walk must be recursive
			// through both objects and arrays.
			name: "a nested read is found",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "p", Type: "override", Properties: raw(`{"a":{"b":[{"c":"$(source.x.y)"}]}}`)},
			}},
			wantErr: `"source" cannot be read here`,
		},
		{
			name: "the offending policy is named",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "my-policy", Type: "override", Properties: raw(`{"image":"$(source.img.image)"}`)},
			}},
			wantErr: `"my-policy"`,
		},
		{
			name: "properties without expressions are accepted",
			af: &Appfile{
				Policies:      []v1beta1.AppPolicy{{Name: "p", Type: "override", Properties: raw(`{"image":"nginx"}`)}},
				WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{step("notify", raw(`{"url":"https://example.com"}`))},
			},
		},
		{
			// A field merely *named* source-ish must not trip the check.
			name: "similarly named fields are accepted",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "p", Type: "override", Properties: raw(`{"fromSourceUrl":"https://example.com","notFromSource":true}`)},
			}},
		},
		{
			name: "absent and empty properties are accepted",
			af: &Appfile{
				Policies:      []v1beta1.AppPolicy{{Name: "p", Type: "override"}},
				WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{step("s", raw(`{}`))},
			},
		},
		{
			// Malformed JSON is the consumer's problem to report, not this check's.
			name: "malformed properties are passed through",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "p", Type: "override", Properties: raw(`{not json`)},
			}},
		},
		{
			name: "an empty appfile is accepted",
			af:   &Appfile{},
		},
		{
			// Without the opt-in, $( ) is ordinary text: a shell command in a
			// policy is not an expression and must not be parsed as one.
			name: "a policy in an application that has not opted in is not read",
			af: &Appfile{app: &v1beta1.Application{}, Policies: []v1beta1.AppPolicy{
				{Name: "p", Type: "override", Properties: raw(`{"cmd":"echo $(date)"}`)},
			}},
		},
		{
			name: "a workflow step in an application that has not opted in is not read",
			af: &Appfile{app: &v1beta1.Application{},
				WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{step("notify", raw(`{"text":"deployed at $(date)"}`))}},
		},
		{
			name: "a workflow step reading an earlier step's output and the iteration is accepted",
			af: &Appfile{WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{
				step("notify", raw(`{"msg":"$(steps.build.outputs.image) for $(each.item.name)"}`)),
			}},
		},
		{
			name: "a policy reading a step's output is refused",
			af: &Appfile{Policies: []v1beta1.AppPolicy{
				{Name: "override-image", Type: "override", Properties: raw(`{"image":"$(steps.build.outputs.image)"}`)},
			}},
			wantErr: `"steps" cannot be read here`,
		},
		{
			// A step renders outside the component workflow, so there is no
			// producer it could wait on.
			name: "a workflow step reading a component is refused",
			af: &Appfile{WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{
				step("notify", raw(`{"msg":"$(component.db.output.status.endpoint)"}`)),
			}},
			wantErr: `"component" cannot be read here`,
		},
		{
			// A placeholder dry-run validated the whole Application first; this is
			// one step's slice of it.
			name: "a dry-run slice without the producer is accepted",
			af: &Appfile{Context: sources.WithComponentPlaceholders(context.Background()),
				app: &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}},
					Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
						{Name: "api", Type: "webservice", Properties: raw(`{"image":"$(component.db.output.status.image)"}`)},
					}}}},
		},
		{
			// Without the opt-in, $( ) is ordinary text - a shell-style variable
			// here - and must not be parsed as an expression.
			name: "an application that has not opted in is not read",
			af: &Appfile{app: &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
				{Name: "api", Type: "webservice", Properties: raw(`{"cmd":["echo","$(SVC_HOST)"]}`)},
			}}}},
		},
		{
			name: "a component reading an unknown component is refused",
			af: &Appfile{app: &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
					{Name: "api", Type: "webservice", Properties: raw(`{"image":"$(component.db.output.status.image)"}`)},
				}}}},
			wantErr: `no component "db"`,
		},
	}

	before := map[string]bool{
		string(features.EnableCelExpressions):      utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCelExpressions),
		string(features.RequireCelExpressionOptIn): utilfeature.DefaultMutableFeatureGate.Enabled(features.RequireCelExpressionOptIn),
	}
	require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
		string(features.EnableCelExpressions): true, string(features.RequireCelExpressionOptIn): true}))
	t.Cleanup(func() { require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(before)) })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A case that names no Application is judged as one that opted in.
			if tc.af.app == nil {
				tc.af.app = &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{oam.AnnotationCelExpressions: "true"}}}
			}
			err := (&Parser{}).validateExpressionSurfaces(context.Background(), tc.af)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected acceptance, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

func TestParsePoliciesLeavesContextExpressionsLiteralWhenExpressionsDisabled(t *testing.T) {
	for name, gates := range map[string]map[string]bool{
		"feature off": {
			string(features.EnableCelExpressions): false,
		},
		"feature on without the opt-in annotation": {
			string(features.EnableCelExpressions):      true,
			string(features.RequireCelExpressionOptIn): true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := map[string]bool{
				string(features.EnableCelExpressions):      utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCelExpressions),
				string(features.RequireCelExpressionOptIn): utilfeature.DefaultMutableFeatureGate.Enabled(features.RequireCelExpressionOptIn),
			}
			require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(gates))
			t.Cleanup(func() { require.NoError(t, utilfeature.DefaultMutableFeatureGate.SetFromMap(before)) })

			const props = `{"namespace":"$(context.namespace)","clusters":["local"]}`
			newAppfile := func() *Appfile {
				app := &v1beta1.Application{
					ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "prod"},
					Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{
						Name: "place", Type: "topology", Properties: &runtime.RawExtension{Raw: []byte(props)},
					}}},
				}
				return &Appfile{Name: "checkout", Namespace: "prod", app: app}
			}
			p := NewApplicationParser(fake.NewClientBuilder().WithScheme(common2.Scheme).Build())

			af := newAppfile()
			require.NoError(t, p.parsePolicies(context.Background(), af))
			require.JSONEq(t, props, string(af.Policies[0].Properties.Raw))

			af = newAppfile()
			require.NoError(t, p.parsePoliciesFromRevision(context.Background(), af))
			require.JSONEq(t, props, string(af.Policies[0].Properties.Raw))
		})
	}
}

// A context expression in any policy has to be substituted before af.Policies
// reaches a consumer.
//
// This is a regression test for a failure that admission could not catch:
// expressions were accepted in every policy's properties but only substituted
// for Application-scoped ones, so a topology policy written
// `namespace: '$(context.namespace)'` applied cleanly and then failed at deploy
// with `namespaces "$(context.namespace)" not found` - the literal used as a
// name.
func TestResolvePolicyExpressions(t *testing.T) {
	newApp := func() *v1beta1.Application {
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "checkout",
				Namespace: "prod",
				Labels:    map[string]string{"owner": "payments"},
			},
		}
	}

	t.Run("substitutes context in a non-scoped policy", func(t *testing.T) {
		af := &Appfile{
			Name:      "checkout",
			Namespace: "prod",
			app:       newApp(),
			Policies: []v1beta1.AppPolicy{{
				Name:       "place",
				Type:       "topology",
				Properties: &runtime.RawExtension{Raw: []byte(`{"namespace":"$(context.namespace)","clusters":["local"]}`)},
			}},
		}
		if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := string(af.Policies[0].Properties.Raw)
		if strings.Contains(got, "$(") {
			t.Fatalf("expression survived into the consumer: %s", got)
		}
		if !strings.Contains(got, `"namespace":"prod"`) {
			t.Fatalf("expected namespace to resolve to prod, got %s", got)
		}
	})

	t.Run("reads app labels and policy identity", func(t *testing.T) {
		af := &Appfile{
			Name:      "checkout",
			Namespace: "prod",
			app:       newApp(),
			Policies: []v1beta1.AppPolicy{{
				Name: "tagger",
				Type: "override",
				Properties: &runtime.RawExtension{Raw: []byte(
					`{"owner":"$(\"owner\" in context.appLabels ? context.appLabels[\"owner\"] : \"none\")","who":"$(context.policyName)"}`)},
			}},
		}
		if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := string(af.Policies[0].Properties.Raw)
		if !strings.Contains(got, `"owner":"payments"`) || !strings.Contains(got, `"who":"tagger"`) {
			t.Fatalf("got %s", got)
		}
	})

	// The Application spec is the author's text and a round-trip must not
	// rewrite it, so the appfile gets a new RawExtension rather than a write
	// into the one the spec shares.
	t.Run("does not rewrite the Application spec", func(t *testing.T) {
		shared := &runtime.RawExtension{Raw: []byte(`{"namespace":"$(context.namespace)"}`)}
		app := newApp()
		app.Spec.Policies = []v1beta1.AppPolicy{{Name: "place", Type: "topology", Properties: shared}}
		af := &Appfile{
			Name:      "checkout",
			Namespace: "prod",
			app:       app,
			Policies:  []v1beta1.AppPolicy{{Name: "place", Type: "topology", Properties: shared}},
		}
		if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(string(app.Spec.Policies[0].Properties.Raw), "$(context.namespace)") {
			t.Fatal("the Application spec was rewritten; it must keep the author's expression")
		}
	})

	// Idempotent: already-resolved properties contain no expression, so a second
	// pass is a no-op rather than an error.
	t.Run("is idempotent", func(t *testing.T) {
		af := &Appfile{
			Name: "checkout", Namespace: "prod", app: newApp(),
			Policies: []v1beta1.AppPolicy{{
				Name: "place", Type: "topology",
				Properties: &runtime.RawExtension{Raw: []byte(`{"namespace":"$(context.namespace)"}`)},
			}},
		}
		for i := 0; i < 2; i++ {
			if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err != nil {
				t.Fatalf("pass %d: %v", i, err)
			}
		}
		if got := string(af.Policies[0].Properties.Raw); !strings.Contains(got, `"namespace":"prod"`) {
			t.Fatalf("got %s", got)
		}
	})

	// `source` is not offered on this surface, so a policy reading one fails
	// here rather than resolving to nothing.
	t.Run("refuses source", func(t *testing.T) {
		af := &Appfile{
			Name: "checkout", Namespace: "prod", app: newApp(),
			Policies: []v1beta1.AppPolicy{{
				Name: "place", Type: "topology",
				Properties: &runtime.RawExtension{Raw: []byte(`{"namespace":"$(source.cfg.namespace)"}`)},
			}},
		}
		if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err == nil {
			t.Fatal("expected reading a source in a policy to fail")
		}
	})
}

// The values this pass supplies must be exactly what PolicyContext declares.
//
// Regression test for a mismatch that failed in both directions at once. The
// pass supplied seven fields while declaring ScopedPolicyContext's twelve, so
// context.appRevisionNum passed admission and died here as an undefined field;
// meanwhile policyName was supplied here but refused at admission, which typed
// policies against the component's context.
//
// Comparing the two directly is what stops them drifting again: a field added to
// the registry without being supplied, or supplied without being declared, fails
// here rather than in someone's Application.
func TestPolicyExpressionValuesMatchPolicyContext(t *testing.T) {
	af := &Appfile{
		Name:            "checkout",
		Namespace:       "prod",
		AppRevisionName: "checkout-v3",
		app: &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{
				Name: "checkout", Namespace: "prod",
				Labels: map[string]string{"owner": "payments"},
			},
		},
		Policies: []v1beta1.AppPolicy{{
			Name: "place", Type: "topology",
			// Reading every declared field proves each is genuinely supplied,
			// rather than merely declared.
			// Embedded in text, so each fragment renders as a string - no
			// interpolation syntax, which is not a legal JSON escape.
			Properties: &runtime.RawExtension{Raw: []byte(`{"probe":"` +
				`$(context.appName)|$(context.namespace)|$(context.appRevision)|` +
				`$(context.appRevisionNum)|$(\"owner\" in context.appLabels ? context.appLabels[\"owner\"] : \"none\")|` +
				`$(\"note\" in context.appAnnotations ? context.appAnnotations[\"note\"] : \"none\")|` +
				`$(context.policyName)|$(context.policyType)"}`)},
		}},
	}

	if err := (&Parser{}).resolvePolicyExpressions(context.Background(), af); err != nil {
		t.Fatalf("every field PolicyContext declares must be supplied: %v", err)
	}
	got := string(af.Policies[0].Properties.Raw)
	if strings.Contains(got, "$(") {
		t.Fatalf("an expression survived: %s", got)
	}
	for _, want := range []string{"checkout", "prod", "checkout-v3", "3", "payments", "place", "topology"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in the resolved properties; got %s", want, got)
		}
	}

	// And the reverse: nothing declared may be missing from the supply.
	for _, field := range propexpr.PolicyContext.ReadableFields() {
		probe := &Appfile{
			Name: "checkout", Namespace: "prod", AppRevisionName: "checkout-v3",
			app:      af.app,
			Policies: []v1beta1.AppPolicy{{Name: "place", Type: "topology"}},
		}
		read := "$(context." + field + ")"
		if field == "appLabels" || field == "appAnnotations" {
			read = `$("k" in context.` + field + ` ? context.` + field + `["k"] : "none")`
		}
		probe.Policies[0].Properties = &runtime.RawExtension{
			Raw: []byte(`{"x":"` + strings.ReplaceAll(read, `"`, `\"`) + `"}`),
		}
		if err := (&Parser{}).resolvePolicyExpressions(context.Background(), probe); err != nil {
			t.Errorf("PolicyContext declares %q but the pass does not supply it: %v", field, err)
		}
	}
}

// The appfile-time pass supplied one context for every policy that reaches it,
// but an Application-scoped policy advertises more than a built-in one:
// clusterVersion, and the policyRevision fields the scoped render produces.
// A scoped policy reading any of them failed here, before the render that could
// have answered it ever ran.
//
// The render-time fields are left for that render. Substituting them here is not
// possible, and failing on them turns an expression the surface advertises into
// a reconciliation error.
func TestResolvePolicyExpressionsOnAnApplicationScopedPolicy(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))

	scoped := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "tagger", Namespace: "vela-system"},
		Spec:       v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope},
	}
	parser := &Parser{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(scoped).Build()}

	af := func(props string) *Appfile {
		return &Appfile{
			Name:      "checkout",
			Namespace: "prod",
			app: &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{
					Name: "checkout", Namespace: "prod",
					Labels: map[string]string{"owner": "payments"},
				},
			},
			Policies: []v1beta1.AppPolicy{{
				Name: "tag", Type: "tagger",
				Properties: &runtime.RawExtension{Raw: []byte(props)},
			}},
		}
	}

	t.Run("a field this pass can supply is substituted", func(t *testing.T) {
		a := af(`{"where":"$(context.appName + \"--\" + context.namespace)"}`)
		require.NoError(t, parser.resolvePolicyExpressions(context.Background(), a))
		require.Contains(t, string(a.Policies[0].Properties.Raw), `"where":"checkout--prod"`)
	})

	t.Run("clusterVersion is supplied, since the surface advertises it", func(t *testing.T) {
		a := af(`{"major":"$(context.clusterVersion.major)"}`)
		require.NoError(t, parser.resolvePolicyExpressions(context.Background(), a))
		require.NotContains(t, string(a.Policies[0].Properties.Raw), "$(")
	})

	t.Run("a render-time field is left for the render", func(t *testing.T) {
		a := af(`{"rev":"$(context.policyRevision)","where":"$(context.namespace)"}`)
		require.NoError(t, parser.resolvePolicyExpressions(context.Background(), a))
		got := string(a.Policies[0].Properties.Raw)
		require.Contains(t, got, `"rev":"$(context.policyRevision)"`,
			"the scoped render is what knows the revision")
		require.Contains(t, got, `"where":"prod"`,
			"a leaf this pass can answer is still answered")
	})
}

// The parser refuses a declared cycle on its own, which is what protects a
// cluster running with the webhook disabled.
//
// It is judged from the spec before any definition is looked up, so the parser
// needs no client to reach the error, and an Application that never opted in to
// expressions is refused just the same.
func TestGenerateAppFileRefusesADeclaredCycle(t *testing.T) {
	cyclic := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "cycle-demo", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "a", Type: "webservice", DependsOn: []string{"b"}},
			{Name: "b", Type: "webservice", DependsOn: []string{"a"}},
		}},
	}

	_, err := NewApplicationParser(nil).GenerateAppFile(context.TODO(), cyclic)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "components wait on each other in a cycle")
}

// An Application rendered from its latest published revision takes the
// revision path, which parses appRev.Spec.Application.Spec and so has to judge
// that spec too. Otherwise a pinned cyclic Application reaches the workflow and
// waits for ever, which is the hang the check exists to stop.
func TestGenerateAppFileFromRevisionRefusesADeclaredCycle(t *testing.T) {
	appRev := &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "cycle-demo-v1", Namespace: "default"},
		Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
			Application: v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "cycle-demo", Namespace: "default"},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
					{Name: "a", Type: "webservice", DependsOn: []string{"b"}},
					{Name: "b", Type: "webservice", DependsOn: []string{"a"}},
				}},
			},
		}},
	}

	_, err := NewApplicationParser(nil).GenerateAppFileFromRevision(context.TODO(), appRev)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "components wait on each other in a cycle")
}

// A revision whose compressed spec could not be decoded reads with no components. Rendering it
// would produce an Application that runs nothing (for vela live-diff, a diff that removes
// everything), so the revision path refuses it.
func TestGenerateAppFileFromRevisionRefusesAnUndecodedRevision(t *testing.T) {
	appRev := &v1beta1.ApplicationRevision{}
	require.NoError(t, json.Unmarshal([]byte(`{"metadata":{"name":"web-v1","namespace":"default"},"spec":{"compression":{"type":"gzip","data":"eHh4"}}}`), appRev))
	require.Error(t, appRev.Spec.DecodeError())

	_, err := NewApplicationParser(nil).GenerateAppFileFromRevision(context.TODO(), appRev)
	require.ErrorContains(t, err, "compressed spec of this ApplicationRevision cannot be used")
}

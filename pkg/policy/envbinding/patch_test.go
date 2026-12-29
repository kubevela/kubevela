/*
 Copyright 2021. The KubeVela Authors.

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

package envbinding

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

func Test_EnvBindApp_GenerateConfiguredApplication(t *testing.T) {
	testCases := map[string]struct {
		baseApp     *v1beta1.Application
		envName     string
		envPatch    v1alpha1.EnvPatch
		expectedApp *v1beta1.Application
		selector    *v1alpha1.EnvSelector
	}{
		"normal-test": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "express-server",
					Type: "webservice",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "ingress-1-20",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"domain": "newTestsvc.example.com",
						}),
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
							"port":  8000,
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "newTestsvc.example.com",
								"http": map[string]interface{}{
									"/": 8000,
								},
							}),
						}},
					}},
				},
			},
		},
		"add-component": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "express-server",
					Type: "webservice",
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "labels",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"test": "label",
						}),
					}},
				}, {
					Name: "new-server",
					Type: "worker",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
						"cmd":   []string{"sleep", "1000"},
					}),
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "labels",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"test": "label",
						}),
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
							"port":  8000,
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "testsvc.example.com",
								"http": map[string]interface{}{
									"/": 8000,
								},
							}),
						}, {
							Type: "labels",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"test": "label",
							}),
						}},
					}, {
						Name: "new-server",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
							"cmd":   []string{"sleep", "1000"},
						}),
						Traits: []common.ApplicationTrait{{
							Type: "labels",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"test": "label",
							}),
						}},
					}},
				},
			},
		},
		"disable-trait": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "express-server",
					Type: "webservice",
					Traits: []v1alpha1.EnvTraitPatch{{
						Type:    "ingress-1-20",
						Disable: true,
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
							"port":  8000,
						}),
						Traits: []common.ApplicationTrait{},
					}},
				},
			},
		},
		"component-selector": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "new-server",
					Type: "worker",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
				}},
			},
			selector: &v1alpha1.EnvSelector{
				Components: []string{"new-server"},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "new-server",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
						}),
					}},
				},
			},
		},
		"empty-component-selector": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "new-server",
					Type: "worker",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
				}},
			},
			selector: &v1alpha1.EnvSelector{
				Components: []string{},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{},
				},
			},
		},
		"patch-external-revision": {
			baseApp: baseApp,
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name:             "express-server",
					Type:             "webservice",
					ExternalRevision: "external-rev",
				}},
			},
			expectedApp: &v1beta1.Application{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "v1beta1",
					Kind:       "Application",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
							"port":  8000,
						}),
						ExternalRevision: "external-rev",
						Traits: []common.ApplicationTrait{{
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "testsvc.example.com",
								"http": map[string]interface{}{
									"/": 8000,
								},
							}),
						}},
					}},
				},
			},
		},
		"patch-all-comp": {
			baseApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
					}},
				},
			},
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "",
					Type: "",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "ingress",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"domain": "b.example.com",
						}),
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "b.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "b.example.com",
							}),
						}},
					}},
				},
			},
		},
		"patch-type-comp": {
			baseApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
					}},
				},
			},
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "",
					Type: "webservice",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "ingress",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"domain": "b.example.com",
						}),
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "b.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
					}},
				},
			},
		},
		"patch-without-type-specified": {
			baseApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
					}},
				},
			},
			envName: "prod",
			envPatch: v1alpha1.EnvPatch{
				Components: []v1alpha1.EnvComponentPatch{{
					Name: "express-worker",
					Type: "",
					Properties: util.Object2RawExtension(map[string]interface{}{
						"image": "busybox",
					}),
					Traits: []v1alpha1.EnvTraitPatch{{
						Type: "ingress",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"domain": "b.example.com",
						}),
					}},
				}},
			},
			expectedApp: &v1beta1.Application{
				Spec: v1beta1.ApplicationSpec{
					Components: []common.ApplicationComponent{{
						Name: "express-server",
						Type: "webservice",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "crccheck/hello-world",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a.example.com",
							}),
						}, {
							Type: "ingress-1-20",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "a-1-20.example.com",
							}),
						}},
					}, {
						Name: "express-worker",
						Type: "worker",
						Properties: util.Object2RawExtension(map[string]interface{}{
							"image": "busybox",
						}),
						Traits: []common.ApplicationTrait{{
							Type: "ingress",
							Properties: util.Object2RawExtension(map[string]interface{}{
								"domain": "b.example.com",
							}),
						}},
					}},
				},
			},
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			app, err := PatchApplication(tc.baseApp, &tc.envPatch, tc.selector)
			r := require.New(t)
			r.NoError(err)
			r.Equal(tc.expectedApp, app)
		})
	}
}

var baseApp = &v1beta1.Application{
	TypeMeta: metav1.TypeMeta{
		APIVersion: "v1beta1",
		Kind:       "Application",
	},
	ObjectMeta: metav1.ObjectMeta{
		Name: "test",
	},
	Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{
			Name: "express-server",
			Type: "webservice",
			Properties: util.Object2RawExtension(map[string]interface{}{
				"image": "crccheck/hello-world",
				"port":  8000,
			}),
			Traits: []common.ApplicationTrait{{
				Type: "ingress-1-20",
				Properties: util.Object2RawExtension(map[string]interface{}{
					"domain": "testsvc.example.com",
					"http": map[string]interface{}{
						"/": 8000,
					},
				}),
			}},
		}},
	},
}

func TestPatchComponentsNamedFallback(t *testing.T) {
	image := func(tag string) *runtime.RawExtension {
		return &runtime.RawExtension{Raw: []byte(`{"image":"` + tag + `"}`)}
	}
	for _, tc := range []struct {
		name    string
		pattern string
		want    []string
	}{
		{"exact match", "web-api", []string{"web:v1", "web-api:v2"}},
		{"unanchored match", "web", []string{"web:v2", "web-api:v2"}},
		{"wildcard match", "web-*", []string{"web:v1", "web-api:v2"}},
		{"new component", "worker", []string{"web:v1", "web-api:v1", "worker:v2"}},
		{"no lowercase letter", "123", []string{"web:v1", "web-api:v1"}},
		{"invalid pattern with lowercase letter", "[a", []string{"web:v1", "web-api:v1", "[a:v2"}},
		{"invalid pattern without lowercase letter", "[", []string{"web:v1", "web-api:v1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
				{Name: "web", Type: "webservice", Properties: image("v1")},
				{Name: "web-api", Type: "webservice", Properties: image("v1")},
			}}}
			patch := &v1alpha1.EnvPatch{Components: []v1alpha1.EnvComponentPatch{
				{Name: tc.pattern, Type: "webservice", Properties: image("v2")},
			}}
			originalBase, originalPatch := base.DeepCopy(), patch.DeepCopy()
			got, err := PatchComponents(base.Spec.Components, patch.Components, nil)
			require.NoError(t, err)
			require.Equal(t, originalBase, base)
			require.Equal(t, originalPatch, patch)
			require.Len(t, got, len(tc.want))
			for i, want := range tc.want {
				name, tag, _ := strings.Cut(want, ":")
				require.Equal(t, name, got[i].Name)
				require.Equal(t, image(tag), got[i].Properties)
			}
		})
	}
}

func BenchmarkPatchComponentsNamedOverride(b *testing.B) {
	for _, name := range []string{"express-server", "express-*", "worker"} {
		b.Run(name, func(b *testing.B) {
			patch := []v1alpha1.EnvComponentPatch{{
				Name:       name,
				Type:       "webservice",
				Properties: &runtime.RawExtension{Raw: []byte(`{"image":"crccheck/hello-world:latest"}`)},
			}}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := PatchComponents(baseApp.Spec.Components, patch, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A patch's type selects the components and traits of the definition it names,
// whether the type was written as a crate reference or as the stored name.
func TestPatchComponentsMatchesACrateTypeHoweverItIsWritten(t *testing.T) {
	props := func(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }
	for name, tc := range map[string]struct{ base, patch, trait, patchTrait string }{
		"reference against stored name": {base: "kit-v1-box", patch: "kit/v1/box", trait: "kit-v1-tag", patchTrait: "kit/v1/tag"},
		"stored name against reference": {base: "kit/v1/box", patch: "kit-v1-box", trait: "kit/v1/tag", patchTrait: "kit-v1-tag"},
		"reference against reference":   {base: "kit/v1/box", patch: "kit/v1/box", trait: "kit/v1/tag", patchTrait: "kit/v1/tag"},
	} {
		t.Run(name, func(t *testing.T) {
			base := []common.ApplicationComponent{{
				Name: "web", Type: tc.base, Properties: props(`{"a":"base"}`),
				Traits: []common.ApplicationTrait{{Type: tc.trait, Properties: props(`{"t":"base"}`)}},
			}}
			for _, compName := range []string{"", "web"} {
				patch := []v1alpha1.EnvComponentPatch{{
					Name: compName, Type: tc.patch, Properties: props(`{"a":"patched"}`),
					Traits: []v1alpha1.EnvTraitPatch{{Type: tc.patchTrait, Properties: props(`{"t":"patched"}`)}},
				}}
				got, err := PatchComponents(base, patch, nil)
				require.NoError(t, err)
				require.Len(t, got, 1)
				require.Equal(t, tc.base, got[0].Type)
				require.JSONEq(t, `{"a":"patched"}`, string(got[0].Properties.Raw))
				require.Len(t, got[0].Traits, 1)
				require.Equal(t, tc.trait, got[0].Traits[0].Type)
				require.JSONEq(t, `{"t":"patched"}`, string(got[0].Traits[0].Properties.Raw))
			}
		})
	}
}

// traitsOfTypes is one trait of each type prefix-0 .. prefix-(n-1).
func traitsOfTypes(prefix string, n int) []v1alpha1.EnvTraitPatch {
	out := make([]v1alpha1.EnvTraitPatch, n)
	for i := range out {
		out[i] = v1alpha1.EnvTraitPatch{Type: fmt.Sprintf("%s-%d", prefix, i)}
	}
	return out
}

func appTraitsOfTypes(prefix string, n int) []common.ApplicationTrait {
	out := make([]common.ApplicationTrait, n)
	for i := range out {
		out[i] = common.ApplicationTrait{Type: fmt.Sprintf("%s-%d", prefix, i)}
	}
	return out
}

// An override or env-binding patch cannot take a component past MaxTraitsPerComponent: the
// render that follows does work per trait, and admission's cap counts only the traits written on
// the component. A patch that carries more than the cap is refused before it is merged, so the
// patched set is never built; a patch that adds traits is refused once the component it patches
// or adds would pass the cap. A component stored with more traits than the cap may still be
// patched as long as the patch adds none.
func TestPatchComponentsCapsThePatchedTraits(t *testing.T) {
	base := []common.ApplicationComponent{{Name: "web", Type: "webservice", Traits: appTraitsOfTypes("t", 10)}}
	var tooMany *TraitCountError

	// A patch adding a component with more traits than the cap.
	_, err := PatchComponents(base, []v1alpha1.EnvComponentPatch{{Name: "extra", Type: "webservice", Traits: traitsOfTypes("p", MaxTraitsPerComponent+1)}}, nil)
	require.ErrorAs(t, err, &tooMany)
	require.Equal(t, "extra", tooMany.Component)
	require.Equal(t, MaxTraitsPerComponent+1, tooMany.Count)

	// A patch of one component carrying more than the cap, even of traits it would merge.
	_, err = PatchComponents(base, []v1alpha1.EnvComponentPatch{{Name: "web", Traits: append(traitsOfTypes("t", 10), traitsOfTypes("t", MaxTraitsPerComponent)...)}}, nil)
	require.ErrorAs(t, err, &tooMany)

	// Patches that each fit, but together take the component past the cap.
	patches := []v1alpha1.EnvComponentPatch{
		{Name: "web", Traits: traitsOfTypes("a", 600)},
		{Name: "", Traits: traitsOfTypes("b", 600)},
	}
	_, err = PatchComponents(base, patches, nil)
	require.ErrorAs(t, err, &tooMany)
	require.Equal(t, "web", tooMany.Component)
	require.Contains(t, err.Error(), "more than the 1000")

	// Up to the cap is fine.
	got, err := PatchComponents(base, []v1alpha1.EnvComponentPatch{{Name: "web", Traits: traitsOfTypes("a", MaxTraitsPerComponent-10)}}, nil)
	require.NoError(t, err)
	require.Len(t, got[0].Traits, MaxTraitsPerComponent)

	// Ratcheted: a component stored over the cap may be patched when the patch adds no trait.
	stored := []common.ApplicationComponent{{Name: "web", Type: "webservice", Traits: appTraitsOfTypes("t", MaxTraitsPerComponent+5)}}
	got, err = PatchComponents(stored, []v1alpha1.EnvComponentPatch{{Name: "web", Traits: []v1alpha1.EnvTraitPatch{{Type: "t-0", Properties: &runtime.RawExtension{Raw: []byte(`{"a":1}`)}}}}}, nil)
	require.NoError(t, err)
	require.Len(t, got[0].Traits, MaxTraitsPerComponent+5)
	_, err = PatchComponents(stored, []v1alpha1.EnvComponentPatch{{Name: "web", Traits: traitsOfTypes("new", 1)}}, nil)
	require.ErrorAs(t, err, &tooMany)
}

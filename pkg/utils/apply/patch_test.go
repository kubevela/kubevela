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

package apply

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/oam-dev/kubevela/pkg/oam"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/google/go-cmp/cmp"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestAddLastAppliedConfig(t *testing.T) {
	cases := map[string]struct {
		reason  string
		obj     runtime.Object
		wantObj runtime.Object
		wantErr error
	}{
		"ErrCannotAccessMetadata": {
			reason:  "An error should be returned if cannot access metadata",
			obj:     testNoMetaObject{},
			wantObj: testNoMetaObject{},
			wantErr: errors.Wrap(fmt.Errorf("object does not implement the Object interfaces"), "cannot access metadata.annotations"),
		},
	}

	for caseName, tc := range cases {
		t.Run(caseName, func(t *testing.T) {
			err := addLastAppliedConfigAnnotation(tc.obj)
			if diff := cmp.Diff(tc.wantObj, tc.obj); diff != "" {
				t.Errorf("\n%s\ngetModifiedConfig(...): -want , +got \n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantErr, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ngetModifiedConfig(...): -want , +got \n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestGetOriginalConfig(t *testing.T) {
	objNoAnno := &unstructured.Unstructured{}
	objNoAnno.SetAnnotations(make(map[string]string))

	objHasAnno := &unstructured.Unstructured{}
	annoMap := make(map[string]string)
	annoMap[oam.AnnotationLastAppliedConfig] = "oam obj record"
	annoMap[corev1.LastAppliedConfigAnnotation] = "kubectl obj record"
	objHasAnno.SetAnnotations(annoMap)

	objOnlyHasKubectlAnno := &unstructured.Unstructured{}
	annoOnlyKubectlMap := make(map[string]string)
	annoOnlyKubectlMap[corev1.LastAppliedConfigAnnotation] = "kubectl obj record"
	objOnlyHasKubectlAnno.SetAnnotations(annoOnlyKubectlMap)

	cases := map[string]struct {
		reason     string
		obj        runtime.Object
		wantConfig string
		wantErr    error
	}{
		"ErrCannotAccessMetadata": {
			reason:  "An error should be returned if cannot access metadata",
			obj:     testNoMetaObject{},
			wantErr: errors.Wrap(fmt.Errorf("object does not implement the Object interfaces"), "cannot access metadata.annotations"),
		},
		"NoAnnotations": {
			reason: "No error should be returned if cannot find last-applied-config annotaion",
			obj:    &unstructured.Unstructured{},
		},
		"LastAppliedConfigAnnotationNotFound": {
			reason: "No error should be returned if cannot find last-applied-config annotaion",
			obj:    objNoAnno,
		},
		"OAMLastAppliedConfigAnnotationFound": {
			reason:     "No error should be returned if find oam last-applied-config annotaion ",
			obj:        objHasAnno,
			wantConfig: "oam obj record",
		},
		"KubectlLastAppliedConfigAnnotationFound": {
			reason:     "No error should be returned if find last-applied-config annotaion, prefer oam annotations, followed by kubectl ",
			obj:        objOnlyHasKubectlAnno,
			wantConfig: "kubectl obj record",
		},
	}

	for caseName, tc := range cases {
		t.Run(caseName, func(t *testing.T) {
			r, err := getOriginalConfiguration(tc.obj)
			if diff := cmp.Diff(tc.wantConfig, string(r)); diff != "" {
				t.Errorf("\n%s\ngetModifiedConfig(...): -want , +got \n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.wantErr, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ngetModifiedConfig(...): -want , +got \n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestWithResourceVersionRejectsOrSkips(t *testing.T) {
	obj := &unstructured.Unstructured{}
	raw := client.RawPatch(types.MergePatchType, []byte(`not json`))
	patch, err := withResourceVersion(raw, obj)
	require.NoError(t, err)
	require.Equal(t, raw, patch, "nothing to compare with when the object has no resource version")

	obj.SetResourceVersion("42")
	_, err = withResourceVersion(raw, obj)
	require.Error(t, err)
}

func TestWithResourceVersionKeepsLargeIntegers(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetResourceVersion("42")
	patch, err := withResourceVersion(client.RawPatch(types.MergePatchType, []byte(`{"spec":{"n":9007199254740993}}`)), obj)
	require.NoError(t, err)
	data, err := patch.Data(obj)
	require.NoError(t, err)
	require.Contains(t, string(data), `"n":9007199254740993`)
	require.Contains(t, string(data), `"resourceVersion":"42"`)
}

func TestLastAppliedRecordStaysUnderTheAnnotationLimit(t *testing.T) {
	object := func(size int) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("core.oam.dev/v1beta1")
		u.SetKind("Application")
		u.SetName("crate-big")
		u.SetAnnotations(map[string]string{"note": "kept"})
		u.Object["spec"] = map[string]interface{}{"payload": strings.Repeat("x", size)}
		return u
	}
	recorded := func(t *testing.T, modified []byte) string {
		t.Helper()
		u := &unstructured.Unstructured{}
		require.NoError(t, u.UnmarshalJSON(modified))
		return u.GetAnnotations()[oam.AnnotationLastAppliedConfig]
	}
	cases := map[string]struct {
		size int
		skip bool
	}{
		"a small object is recorded":      {size: 1024},
		"one past the limit is not":       {size: 300 * 1024, skip: true},
		"one just under the limit is not": {size: 256*1024 - 200, skip: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			created := object(tc.size)
			require.NoError(t, addLastAppliedConfigAnnotation(created))
			modified, err := getModifiedConfiguration(object(tc.size), true)
			require.NoError(t, err)
			for path, got := range map[string]string{"create": created.GetAnnotations()[oam.AnnotationLastAppliedConfig], "update": recorded(t, modified)} {
				if tc.skip {
					require.True(t, got == oam.SkipLastAppliedConfigDash, "%s recorded %d bytes", path, len(got))
				} else {
					require.Contains(t, got, `"payload"`, path)
				}
			}
			require.Equal(t, "kept", created.GetAnnotations()["note"])
		})
	}
}

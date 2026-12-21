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
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/oam-dev/kubevela/pkg/oam"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/google/go-cmp/cmp"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
		"a small object is recorded":                   {size: 1024},
		"one past the limit is not":                    {size: 300 * 1024, skip: true},
		"one whose record would pass the limit is not": {size: 256*1024 - 200, skip: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			created := object(tc.size)
			require.NoError(t, addLastAppliedConfigAnnotation(created))
			modified, err := getModifiedConfiguration(object(tc.size), true, nil)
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

func TestLastAppliedRecordCountsTheTimeAsWritten(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetName("near-the-limit")
	annots := map[string]string{"note": "kept"}
	config := func(size int) []byte {
		empty := `{"data":{"payload":""}}`
		return []byte(`{"data":{"payload":"` + strings.Repeat("x", size-len(empty)) + `"}}`)
	}
	// The time is local: RFC3339 writes it with Z in UTC and with an offset elsewhere.
	for _, appliedTime := range []string{"2026-12-21T10:00:00Z", "2026-12-21T11:00:00+01:00"} {
		t.Run(appliedTime, func(t *testing.T) {
			free := apivalidation.TotalAnnotationSizeLimitB - len(oam.AnnotationLastAppliedConfig) - len(oam.AnnotationLastAppliedTime) - len(appliedTime) - len("note") - len("kept")
			require.NotEqual(t, oam.SkipLastAppliedConfigDash, lastAppliedRecord(obj, annots, nil, config(free-3), appliedTime), "a record 3 bytes under the limit is kept")
			got := lastAppliedRecord(obj, annots, nil, config(free+1), appliedTime)
			require.True(t, got == oam.SkipLastAppliedConfigDash, "recorded %d bytes one byte past the limit", len(got))
		})
	}
	t.Run("a patch keeps the time on the server", func(t *testing.T) {
		now, kept := "2026-12-21T10:00:00Z", "2026-12-20T11:00:00+01:00"
		live := map[string]string{oam.AnnotationLastAppliedTime: kept}
		free := apivalidation.TotalAnnotationSizeLimitB - len(oam.AnnotationLastAppliedConfig) - len(oam.AnnotationLastAppliedTime) - len(kept) - len("note") - len("kept")
		require.NotEqual(t, oam.SkipLastAppliedConfigDash, lastAppliedRecord(obj, annots, live, config(free-3), now), "a record 3 bytes under the limit is kept")
		got := lastAppliedRecord(obj, annots, live, config(free+1), now)
		require.True(t, got == oam.SkipLastAppliedConfigDash, "recorded %d bytes one byte past the limit with the time on the server", len(got))
	})
}

// readBack is obj as a workflow step that patches it hands it on: read from
// the server, its server-owned fields filled.
func readBack(obj *unstructured.Unstructured) *unstructured.Unstructured {
	obj = obj.DeepCopy()
	obj.SetResourceVersion("4242")
	obj.SetUID("0b6e5c5e-1111-2222-3333-444455556666")
	obj.SetGeneration(3)
	obj.SetCreationTimestamp(metav1.Now())
	obj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl", Operation: metav1.ManagedFieldsOperationUpdate}})
	obj.SetSelfLink("/apis/example/" + obj.GetName())
	deleting := metav1.Now()
	obj.SetDeletionTimestamp(&deleting)
	grace := int64(30)
	obj.SetDeletionGracePeriodSeconds(&grace)
	return obj
}

var serverOwned = []string{"resourceVersion", "uid", "generation", "creationTimestamp", "managedFields",
	"selfLink", "deletionTimestamp", "deletionGracePeriodSeconds"}

func patchTargets() map[string]*unstructured.Unstructured {
	sa := &unstructured.Unstructured{}
	sa.SetAPIVersion("v1")
	sa.SetKind("ServiceAccount")
	sa.SetName("patched")
	sa.SetNamespace("default")
	cr := &unstructured.Unstructured{}
	cr.SetAPIVersion("keda.sh/v1alpha1")
	cr.SetKind("ScaledObject")
	cr.SetName("patched")
	cr.SetNamespace("default")
	cr.Object["spec"] = map[string]interface{}{"minReplicaCount": int64(1)}
	return map[string]*unstructured.Unstructured{"a built-in kind": sa, "a custom resource": cr}
}

func TestLastAppliedRecordLeavesOutServerFields(t *testing.T) {
	for name, obj := range patchTargets() {
		t.Run(name, func(t *testing.T) {
			created := readBack(obj)
			require.NoError(t, addLastAppliedConfigAnnotation(created))
			modified, err := getModifiedConfiguration(readBack(obj), true, nil)
			require.NoError(t, err)
			updated := &unstructured.Unstructured{}
			require.NoError(t, updated.UnmarshalJSON(modified))
			for path, record := range map[string]string{
				"create": created.GetAnnotations()[oam.AnnotationLastAppliedConfig],
				"update": updated.GetAnnotations()[oam.AnnotationLastAppliedConfig],
			} {
				require.Contains(t, record, `"name":"patched"`, path)
				for _, field := range serverOwned {
					require.NotContains(t, record, `"`+field+`"`, path)
				}
			}
		})
	}
}

func TestThreeWayMergeIgnoresServerFieldsInAnOldRecord(t *testing.T) {
	for name, obj := range patchTargets() {
		t.Run(name, func(t *testing.T) {
			current := readBack(obj)
			record, err := json.Marshal(readBack(obj).Object)
			require.NoError(t, err)
			current.SetAnnotations(map[string]string{oam.AnnotationLastAppliedConfig: string(record)})

			desired := obj.DeepCopy()
			desired.SetLabels(map[string]string{"changed": "true"})
			patch, err := threeWayMergePatch(current, desired, &applyAction{updateAnnotation: true})
			require.NoError(t, err)
			data, err := patch.Data(desired)
			require.NoError(t, err)
			content := map[string]interface{}{}
			require.NoError(t, json.Unmarshal(data, &content))
			metadata, _ := content["metadata"].(map[string]interface{})
			require.Equal(t, map[string]interface{}{"changed": "true"}, metadata["labels"])
			for _, field := range serverOwned {
				require.NotContains(t, metadata, field)
			}
		})
	}
}

func TestThreeWayMergeLeavesServerFieldsOfAReadBackObjectAlone(t *testing.T) {
	for name, obj := range patchTargets() {
		t.Run(name, func(t *testing.T) {
			current := readBack(obj)
			current.SetGeneration(4)
			current.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "another-controller", Operation: metav1.ManagedFieldsOperationUpdate}})

			desired := readBack(obj)
			desired.SetLabels(map[string]string{"changed": "true"})
			patch, err := threeWayMergePatch(current, desired, &applyAction{updateAnnotation: true})
			require.NoError(t, err)
			data, err := patch.Data(desired)
			require.NoError(t, err)
			content := map[string]interface{}{}
			require.NoError(t, json.Unmarshal(data, &content))
			metadata, _ := content["metadata"].(map[string]interface{})
			require.Equal(t, map[string]interface{}{"changed": "true"}, metadata["labels"])
			for _, field := range serverOwned {
				require.NotContains(t, metadata, field)
			}
		})
	}
}

func TestThreeWayMergeKeepsTheResourceVersionOfAStaleRead(t *testing.T) {
	read := patchTargets()["a custom resource"]
	read = readBack(read)
	read.SetResourceVersion("10")
	record, err := json.Marshal(read.Object)
	require.NoError(t, err)

	current := read.DeepCopy()
	current.SetResourceVersion("11")
	current.Object["spec"] = map[string]interface{}{"minReplicaCount": int64(3)}
	current.SetAnnotations(map[string]string{oam.AnnotationLastAppliedConfig: string(record)})

	desired := read.DeepCopy()
	desired.SetAnnotations(map[string]string{"example.com/paused": "true"})
	patch, err := threeWayMergePatch(current, desired, &applyAction{updateAnnotation: true})
	require.NoError(t, err)
	data, err := patch.Data(desired)
	require.NoError(t, err)
	content := map[string]interface{}{}
	require.NoError(t, json.Unmarshal(data, &content))
	metadata, _ := content["metadata"].(map[string]interface{})
	require.Equal(t, "10", metadata["resourceVersion"], "the API server refuses a patch made from a stale read")
}

func TestLastAppliedRecordCountsAnnotationsOnlyTheLiveObjectHas(t *testing.T) {
	desired := &unstructured.Unstructured{}
	desired.SetAPIVersion("core.oam.dev/v1alpha1")
	desired.SetKind("Policy")
	desired.SetName("adopted")
	desired.Object["properties"] = map[string]interface{}{"payload": strings.Repeat("x", 140*1024)}
	kubectlRecord, err := json.Marshal(desired.Object)
	require.NoError(t, err)
	current := desired.DeepCopy()
	current.SetResourceVersion("7")
	current.SetAnnotations(map[string]string{corev1.LastAppliedConfigAnnotation: string(kubectlRecord)})

	patch, err := threeWayMergePatch(current, desired, &applyAction{updateAnnotation: true})
	require.NoError(t, err)
	data, err := patch.Data(desired)
	require.NoError(t, err)
	content := map[string]interface{}{}
	require.NoError(t, json.Unmarshal(data, &content))
	metadata, _ := content["metadata"].(map[string]interface{})
	annotations, _ := metadata["annotations"].(map[string]interface{})
	record, _ := annotations[oam.AnnotationLastAppliedConfig].(string)
	require.True(t, record == oam.SkipLastAppliedConfigDash, "recorded %d bytes beside kubectl's record", len(record))
}

func TestLastAppliedRecordLeavesOutLiveAnnotationsThePatchRemoves(t *testing.T) {
	desired := &unstructured.Unstructured{}
	desired.SetAPIVersion("core.oam.dev/v1alpha1")
	desired.SetKind("Policy")
	desired.SetName("shrinking")
	desired.Object["properties"] = map[string]interface{}{"payload": strings.Repeat("x", 130*1024)}
	// What was applied before carried a large annotation the render has dropped.
	before := desired.DeepCopy()
	before.SetAnnotations(map[string]string{"example.com/notes": strings.Repeat("n", 150*1024)})
	record, err := json.Marshal(before.Object)
	require.NoError(t, err)
	current := before.DeepCopy()
	current.SetResourceVersion("7")
	current.SetAnnotations(map[string]string{"example.com/notes": strings.Repeat("n", 150*1024), oam.AnnotationLastAppliedConfig: string(record)})

	patch, err := threeWayMergePatch(current, desired, &applyAction{updateAnnotation: true})
	require.NoError(t, err)
	data, err := patch.Data(desired)
	require.NoError(t, err)
	content := map[string]interface{}{}
	require.NoError(t, json.Unmarshal(data, &content))
	metadata, _ := content["metadata"].(map[string]interface{})
	annotations, _ := metadata["annotations"].(map[string]interface{})
	require.Contains(t, annotations, "example.com/notes", "the patch removes the dropped annotation")
	require.Nil(t, annotations["example.com/notes"])
	got, _ := annotations[oam.AnnotationLastAppliedConfig].(string)
	require.NotEqual(t, oam.SkipLastAppliedConfigDash, got, "the annotation the patch removes is not counted")
}

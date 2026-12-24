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
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	corev1 "k8s.io/api/core/v1"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/jsonmergepatch"
	"k8s.io/apimachinery/pkg/util/mergepatch"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/oam"
)

var k8sScheme = runtime.NewScheme()
var metadataAccessor = meta.NewAccessor()

func init() {
	_ = clientgoscheme.AddToScheme(k8sScheme)
}

// threeWayMergePatch creates a patch by computing a three way diff based on
// its current state, modified state, and last-applied-state recorded in the
// annotation.
func threeWayMergePatch(currentObj, modifiedObj client.Object, a *applyAction) (client.Patch, error) {
	current, err := json.Marshal(currentObj)
	if err != nil {
		return nil, err
	}
	original, err := getOriginalConfiguration(currentObj)
	if err != nil {
		return nil, err
	}
	modified, err := getModifiedConfiguration(modifiedObj, a.updateAnnotation, keptAnnotations(currentObj.GetAnnotations(), original))
	if err != nil {
		return nil, err
	}

	var patchType types.PatchType
	var patchData []byte
	var lookupPatchMeta strategicpatch.LookupPatchMeta

	versionedObject, err := k8sScheme.New(currentObj.GetObjectKind().GroupVersionKind())
	switch {
	case runtime.IsNotRegisteredError(err):
		// use JSONMergePatch for custom resources
		// because StrategicMergePatch doesn't support custom resources
		patchType = types.MergePatchType
		preconditions := []mergepatch.PreconditionFunc{
			mergepatch.RequireKeyUnchanged("apiVersion"),
			mergepatch.RequireKeyUnchanged("kind"),
			mergepatch.RequireMetadataKeyUnchanged("name")}
		patchData, err = jsonmergepatch.CreateThreeWayJSONMergePatch(original, modified, current, preconditions...)
		if err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		// use StrategicMergePatch for K8s built-in resources
		patchType = types.StrategicMergePatchType
		lookupPatchMeta, err = strategicpatch.NewPatchMetaFromStruct(versionedObject)
		if err != nil {
			return nil, err
		}
		patchData, err = strategicpatch.CreateThreeWayMergePatch(original, modified, current, lookupPatchMeta, true)
		if err != nil {
			return nil, err
		}
	}
	if a != nil && len(a.ignorePaths) > 0 {
		patchData, err = stripIgnoredPathsFromPatch(patchData, a.ignorePaths)
		if err != nil {
			return nil, err
		}
	}
	return client.RawPatch(patchType, patchData), nil
}

// stripIgnoredPathsFromPatch removes non-indexed protected field paths from a merge patch
// JSON payload and prunes any parent maps that become empty as a result. Indexed paths
// (containing '[') are omitted here because StrategicMergePatch keys list entries by merge
// key rather than positional index; those are already aligned via syncIgnoredPathsFromExisting.
func stripIgnoredPathsFromPatch(patchData []byte, paths []string) ([]byte, error) {
	if len(patchData) == 0 || string(patchData) == "{}" || len(paths) == 0 {
		return patchData, nil
	}
	patchMap := map[string]interface{}{}
	decoder := json.NewDecoder(bytes.NewReader(patchData))
	decoder.UseNumber() // keep large integers exact
	if err := decoder.Decode(&patchMap); err != nil {
		return nil, errors.Wrap(err, "unmarshal patch data before stripping ignored paths")
	}
	mutated := false
	paved := fieldpath.Pave(patchMap)
	for _, path := range paths {
		if path == "" || path == "*" || strings.Contains(path, "[") {
			continue
		}
		if _, err := paved.GetValue(path); err != nil {
			if fieldpath.IsNotFound(err) {
				continue
			}
			return nil, errors.Wrapf(err, "inspect ignored field path %q in patch", path)
		}
		if err := paved.DeleteField(path); err != nil && !fieldpath.IsNotFound(err) {
			return nil, errors.Wrapf(err, "delete ignored field path %q from patch", path)
		}
		mutated = true
	}
	if !mutated {
		return patchData, nil
	}
	pruneEmptyMaps(patchMap)
	return json.Marshal(patchMap)
}

func pruneEmptyMaps(m map[string]interface{}) {
	for k, v := range m {
		if child, ok := v.(map[string]interface{}); ok {
			pruneEmptyMaps(child)
			if len(child) == 0 {
				delete(m, k)
			}
		}
	}
}

// keptAnnotations are the live annotations a patch made from original leaves
// in place: those original does not hold, since the patch removes the ones it
// holds that the desired object has dropped.
func keptAnnotations(live map[string]string, original []byte) map[string]string {
	var applied struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if len(original) > 0 {
		_ = json.Unmarshal(original, &applied)
	}
	kept := make(map[string]string, len(live))
	for k, v := range live {
		if _, ok := applied.Metadata.Annotations[k]; !ok {
			kept[k] = v
		}
	}
	return kept
}

// withResourceVersion makes the patch apply only to obj's current version.
func withResourceVersion(patch client.Patch, obj client.Object) (client.Patch, error) {
	rv := obj.GetResourceVersion()
	if rv == "" {
		return patch, nil
	}
	data, err := patch.Data(obj)
	if err != nil {
		return nil, err
	}
	content := map[string]interface{}{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // keep large integers exact
	if err = decoder.Decode(&content); err != nil {
		return nil, err
	}
	metadata, _ := content["metadata"].(map[string]interface{})
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	metadata["resourceVersion"] = rv
	content["metadata"] = metadata
	if data, err = json.Marshal(content); err != nil {
		return nil, err
	}
	return client.RawPatch(patch.Type(), data), nil
}

// addLastAppliedConfigAnnotation creates annotation recording current configuration as
// original configuration for latter use in computing a three way diff
func addLastAppliedConfigAnnotation(obj runtime.Object) error {
	config, err := getModifiedConfiguration(obj, false, nil)
	if err != nil {
		return err
	}
	annots, _ := metadataAccessor.Annotations(obj)
	if annots == nil {
		annots = make(map[string]string)
	}
	annots[oam.AnnotationLastAppliedConfig] = lastAppliedRecord(obj, annots, nil, config, annots[oam.AnnotationLastAppliedTime])
	return metadataAccessor.SetAnnotations(obj, annots)
}

// lastAppliedRecord is the AnnotationLastAppliedConfig value for config among
// annots, the object's own, and live, those of the object on the server, which
// a patch keeps when annots lacks them: config without the fields the server
// owns, or the opt-out sentinel when the record would take the annotations
// past the API server's 256 KiB limit, which would refuse the whole object.
func lastAppliedRecord(obj runtime.Object, annots, live map[string]string, config []byte, appliedTime string) string {
	config = withoutFields(config, serverFields)
	// The last-applied time is stamped alongside the record. A patch does not
	// send it, so the object can keep the time it carries or the one on the
	// server instead.
	timeSize := max(len(appliedTime), len(annots[oam.AnnotationLastAppliedTime]), len(live[oam.AnnotationLastAppliedTime]))
	size := len(oam.AnnotationLastAppliedConfig) + len(config) + len(oam.AnnotationLastAppliedTime) + timeSize
	for k, v := range annots {
		if k != oam.AnnotationLastAppliedConfig && k != oam.AnnotationLastAppliedTime {
			size += len(k) + len(v)
		}
	}
	for k, v := range live {
		if _, ok := annots[k]; !ok && k != oam.AnnotationLastAppliedConfig && k != oam.AnnotationLastAppliedTime {
			size += len(k) + len(v)
		}
	}
	if size > apivalidation.TotalAnnotationSizeLimitB {
		name, _ := metadataAccessor.Name(obj)
		namespace, _ := metadataAccessor.Namespace(obj)
		klog.V(4).InfoS("Not recording the last-applied configuration: it would pass the annotation limit, so fields dropped from the object are no longer removed",
			"kind", obj.GetObjectKind().GroupVersionKind().Kind, "namespace", namespace, "name", name, "annotationBytes", size)
		return oam.SkipLastAppliedConfigDash
	}
	return string(config)
}

// serverFields are the metadata fields the API server sets. An object read
// back from the server (a workflow step's kube.#Patch) carries them, but they
// are never configuration, so the record never holds them: a record that did
// would read as their removal on the next apply (resourceVersion: null, which
// is refused).
var serverFields = []string{"resourceVersion", "uid", "generation", "creationTimestamp", "managedFields",
	"selfLink", "deletionTimestamp", "deletionGracePeriodSeconds"}

// patchedServerFields are the serverFields a patch leaves out, so it never
// writes back what it read (another manager's managedFields). resourceVersion
// stays: a rendered object has none, and a read one's matches the live object
// unless the read is stale, when the API server refuses the patch.
var patchedServerFields = []string{"uid", "generation", "creationTimestamp", "managedFields",
	"selfLink", "deletionTimestamp", "deletionGracePeriodSeconds"}

// withoutFields is the object config without the metadata fields named.
// A config that is not a JSON object is returned as it is, for the merge to
// report.
func withoutFields(config []byte, fields []string) []byte {
	content := map[string]interface{}{}
	decoder := json.NewDecoder(bytes.NewReader(config))
	decoder.UseNumber() // keep large integers exact
	if err := decoder.Decode(&content); err != nil {
		return config
	}
	metadata, _ := content["metadata"].(map[string]interface{})
	found := false
	for _, f := range fields {
		if _, ok := metadata[f]; ok {
			delete(metadata, f)
			found = true
		}
	}
	if !found {
		return config
	}
	if out, err := json.Marshal(content); err == nil {
		return out
	}
	return config
}

// getModifiedConfiguration serializes the object into byte stream, without
// its patchedServerFields. If `updateAnnotation` is true, it embeds the result
// as an annotation in the modified configuration; live are the annotations of
// the object on the server, if it exists.
func getModifiedConfiguration(obj runtime.Object, updateAnnotation bool, live map[string]string) ([]byte, error) {
	annots, err := metadataAccessor.Annotations(obj)
	if err != nil {
		return nil, errors.Wrap(err, "cannot access metadata.annotations")
	}
	if annots == nil {
		annots = make(map[string]string)
	}

	original := annots[oam.AnnotationLastAppliedConfig]
	// remove the annotation to avoid recursion
	delete(annots, oam.AnnotationLastAppliedConfig)
	_ = metadataAccessor.SetAnnotations(obj, annots)
	// do not include an empty map
	if len(annots) == 0 {
		_ = metadataAccessor.SetAnnotations(obj, nil)
	}

	var modified []byte
	modified, err = json.Marshal(obj)
	if err != nil {
		return nil, err
	}

	appliedTime := time.Now().Format(time.RFC3339)
	if updateAnnotation {
		annots[oam.AnnotationLastAppliedConfig] = lastAppliedRecord(obj, annots, live, modified, appliedTime)
		err = metadataAccessor.SetAnnotations(obj, annots)
		if err != nil {
			return nil, err
		}
		modified, err = json.Marshal(obj)
		if err != nil {
			return nil, err
		}
	}

	modified = withoutFields(modified, patchedServerFields)

	// restore original annotations back to the object
	annots[oam.AnnotationLastAppliedConfig] = original
	annots[oam.AnnotationLastAppliedTime] = appliedTime
	_ = metadataAccessor.SetAnnotations(obj, annots)
	return modified, nil
}

// getOriginalConfiguration gets original configuration of the object
// form the annotation, or nil if no annotation found.
func getOriginalConfiguration(obj runtime.Object) ([]byte, error) {
	annots, err := metadataAccessor.Annotations(obj)
	if err != nil {
		return nil, errors.Wrap(err, "cannot access metadata.annotations")
	}
	if annots == nil {
		return nil, nil
	}

	oamOriginal, oamOk := annots[oam.AnnotationLastAppliedConfig]
	if oamOk {
		if oam.IsSkipLastAppliedConfig(oamOriginal) {
			return nil, nil
		}
		return withoutFields([]byte(oamOriginal), serverFields), nil
	}

	kubectlOriginal, kubectlOK := annots[corev1.LastAppliedConfigAnnotation]
	if kubectlOK {
		return withoutFields([]byte(kubectlOriginal), serverFields), nil
	}
	return nil, nil
}

func isEmptyPatch(patch client.Patch) bool {
	if patch == nil {
		return true
	}
	data, _ := patch.Data(nil)
	return data != nil && string(data) == "{}"
}

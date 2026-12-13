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

package scopeconfine

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// AnnotationClusterScopedGrant carries, from the render to dispatch, that a
// system definition granted an object: a cluster-scoped one, or one in the
// system namespace. Its value is an HMAC under a key that exists only in
// this process, over what it grants (cluster-scoped, or the namespace), the
// owner's namespace and the object's group, kind and name, so neither a
// template nor a workflow step can write one that verifies, and a mark for
// one grant does not stand for the other. Check removes it.
const AnnotationClusterScopedGrant = "app.oam.dev/cluster-scoped-grant"

const (
	purposeClusterScoped   = "cluster-scoped"
	purposeSystemNamespace = "namespace"
)

var markKey = func() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}()

func markFor(owner, purpose, namespace string, obj *unstructured.Unstructured) string {
	gvk := obj.GroupVersionKind()
	h := hmac.New(sha256.New, markKey)
	for _, part := range []string{purpose, namespace, owner, gvk.Group, gvk.Kind, obj.GetName()} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// setMark sets the mark on obj's raw annotations, so an annotation of another type, which
// GetAnnotations drops with every other, is kept as written.
func setMark(obj *unstructured.Unstructured, value string) {
	if raw, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", "annotations"); raw != nil {
		if ann, ok := raw.(map[string]interface{}); ok {
			ann[AnnotationClusterScopedGrant] = value
			return
		}
	}
	_ = unstructured.SetNestedField(obj.Object, map[string]interface{}{AnnotationClusterScopedGrant: value}, "metadata", "annotations")
}

// markOf is obj's mark, read from its raw annotations.
func markOf(obj *unstructured.Unstructured) string {
	v, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", "annotations", AnnotationClusterScopedGrant)
	s, _ := v.(string)
	return s
}

// Mark records on obj, a cluster-scoped object, that a system definition
// granted it to the Application in owner.
func Mark(owner string, obj *unstructured.Unstructured) {
	setMark(obj, markFor(owner, purposeClusterScoped, "", obj))
}

// MarkSystemNamespace records on obj, an object in the system namespace,
// that a system definition granted it to the Application in owner.
func MarkSystemNamespace(owner string, obj *unstructured.Unstructured) {
	setMark(obj, markFor(owner, purposeSystemNamespace, obj.GetNamespace(), obj))
}

// Unmark removes any mark from obj.
func Unmark(obj *unstructured.Unstructured) {
	ann, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", "annotations")
	m, ok := ann.(map[string]interface{})
	if !ok {
		return
	}
	if _, ok := m[AnnotationClusterScopedGrant]; !ok {
		return
	}
	delete(m, AnnotationClusterScopedGrant)
	if len(m) == 0 {
		unstructured.RemoveNestedField(obj.Object, "metadata", "annotations")
	}
}

// marks is what a mark on an object verified for.
type marks struct{ clusterScoped, systemNamespace bool }

func verify(owner, got string, obj *unstructured.Unstructured) marks {
	if owner == "" || got == "" {
		return marks{}
	}
	return marks{
		clusterScoped:   hmac.Equal([]byte(got), []byte(markFor(owner, purposeClusterScoped, "", obj))),
		systemNamespace: hmac.Equal([]byte(got), []byte(markFor(owner, purposeSystemNamespace, obj.GetNamespace(), obj))),
	}
}

// hasMark reports what obj's mark verifies for owner, keeping it.
func hasMark(owner string, obj *unstructured.Unstructured) marks {
	return verify(owner, markOf(obj), obj)
}

// takeMark removes obj's mark and reports what it verified for owner.
func takeMark(owner string, obj *unstructured.Unstructured) marks {
	m := hasMark(owner, obj)
	Unmark(obj)
	return m
}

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

package appfile

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestALastAppliedOptOutIsNotInherited(t *testing.T) {
	render := func(appValue, own string) (string, bool) {
		af := &Appfile{AppAnnotations: map[string]string{oam.AnnotationLastAppliedConfig: appValue, "team": "a"}}
		obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap"}}
		if own != "" {
			obj.SetAnnotations(map[string]string{oam.AnnotationLastAppliedConfig: own})
		}
		af.filterAndSetAnnotations(obj)
		require.Equal(t, "a", obj.GetAnnotations()["team"], "other annotations still pass down")
		v, ok := obj.GetAnnotations()[oam.AnnotationLastAppliedConfig]
		return v, ok
	}

	for _, optOut := range []string{"-", "skip"} {
		_, ok := render(optOut, "")
		require.False(t, ok, "an Application dispatched with %q does not pass it to what it renders", optOut)
		v, _ := render(optOut, "skip")
		require.Equal(t, "skip", v, "a resource's own opt-out stays")
	}
	v, _ := render("-", `{"own":true}`)
	require.Equal(t, `{"own":true}`, v, "a resource's own value wins over the Application's")
}

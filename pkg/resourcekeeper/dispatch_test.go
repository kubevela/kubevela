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

package resourcekeeper

import (
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestIsNamespaceNotFound(t *testing.T) {
	namespaces, configMaps := schema.GroupResource{Resource: "namespaces"}, schema.GroupResource{Resource: "configmaps"}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"the namespace":         {kerrors.NewNotFound(namespaces, "demo"), true},
		"the namespace wrapped": {errors.Wrap(kerrors.NewNotFound(namespaces, "demo"), "cannot create object"), true},
		"another namespace":     {kerrors.NewNotFound(namespaces, "other"), false},
		"another kind":          {kerrors.NewNotFound(configMaps, "demo"), false},
		"another group":         {kerrors.NewNotFound(schema.GroupResource{Group: "example.com", Resource: "namespaces"}, "demo"), false},
		"another reason":        {kerrors.NewForbidden(namespaces, "demo", errors.New("terminating")), false},
		"not an API error":      {errors.New(`namespaces "demo" not found`), false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, isNamespaceNotFound(tc.err, "demo"))
		})
	}
}

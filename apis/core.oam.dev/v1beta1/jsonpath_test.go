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

package v1beta1

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/util/jsonpath"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
)

// kubectl-style jsonpath (vela revision get -o jsonpath=...) walks these types by reflection, and
// client-go's jsonpath takes the last field without a json name for the inline one. The
// json:"-" UndecodedReason must not be that field, or every path through the inline compressible
// fields reads as missing.
func TestJSONPathReadsThroughTheInlineFields(t *testing.T) {
	read := func(obj interface{}, path string) string {
		t.Helper()
		jp := jsonpath.New("").AllowMissingKeys(true)
		require.NoError(t, jp.Parse(path))
		buf := &bytes.Buffer{}
		require.NoError(t, jp.Execute(buf, obj))
		return buf.String()
	}

	rev := &ApplicationRevision{}
	rev.Spec.Application.Spec.Components = []common.ApplicationComponent{{Name: "test-server", Type: "webservice"}}
	require.Equal(t, "webservice", read(rev, `{.spec.application.spec.components[0].type}`))
	require.Equal(t, "webservice", read(rev, `{.spec.application.spec.components[?(@.name=="test-server")].type}`))

	rt := &ResourceTracker{}
	rt.Spec.ManagedResources = []ManagedResource{{OAMObjectReference: common.OAMObjectReference{Component: "web"}}}
	require.Equal(t, "web", read(rt, `{.spec.managedResources[0].component}`))
}

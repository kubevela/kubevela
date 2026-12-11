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

package util_test

import (
	"context"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/stretchr/testify/assert"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

func setDefaultAutoUpdate(t *testing.T, on bool) {
	t.Helper()
	orig := oam.ApplicationDefaultAutoUpdate
	oam.ApplicationDefaultAutoUpdate = on
	t.Cleanup(func() { oam.ApplicationDefaultAutoUpdate = orig })
}

func TestIsAutoUpdate(t *testing.T) {
	pinned := map[string]string{oam.AnnotationPublishVersion: "alpha"}
	testCases := map[string]struct {
		annotations map[string]string
		defaultOff  bool
		defaultOn   bool
	}{
		"no annotations":          {annotations: nil, defaultOn: true},
		"annotation absent":       {annotations: map[string]string{"other": "x"}, defaultOn: true},
		"annotation true":         {annotations: map[string]string{oam.AnnotationAutoUpdate: "true"}, defaultOff: true, defaultOn: true},
		"annotation false":        {annotations: map[string]string{oam.AnnotationAutoUpdate: "false"}},
		"annotation empty":        {annotations: map[string]string{oam.AnnotationAutoUpdate: ""}},
		"annotation another word": {annotations: map[string]string{oam.AnnotationAutoUpdate: "yes"}},
		"publishVersion pins it":  {annotations: pinned},
		"empty publishVersion":    {annotations: map[string]string{oam.AnnotationPublishVersion: ""}},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			setDefaultAutoUpdate(t, false)
			assert.Equal(t, tc.defaultOff, util.IsAutoUpdate(tc.annotations), "default off")
			setDefaultAutoUpdate(t, true)
			assert.Equal(t, tc.defaultOn, util.IsAutoUpdate(tc.annotations), "default on")
		})
	}
}

func TestGetCapabilityDefinitionAutoUpdateByDefault(t *testing.T) {
	// followsLatest reports whether the lookup listed the definition's revisions to find the
	// latest in the requested range, which only an auto-updating Application does.
	followsLatest := func(t *testing.T, annotations map[string]string) bool {
		t.Helper()
		listed := false
		cli := test.MockClient{MockList: func(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
			listed = true
			revisions := getComponentDefRevisionList()
			revisions.DeepCopyInto(list.(*v1beta1.DefinitionRevisionList))
			return nil
		}, MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
			if rev, ok := obj.(*v1beta1.DefinitionRevision); ok {
				componentDefinitionRevision.DeepCopyInto(rev)
			}
			return nil // the live definition sets no spec.version, so @v1 names revision 1
		}}
		err := util.GetCapabilityDefinition(context.Background(), &cli, new(v1beta1.ComponentDefinition), "configmap-component@v1", annotations)
		assert.NoError(t, err)
		return listed
	}

	setDefaultAutoUpdate(t, true)
	assert.True(t, followsLatest(t, nil), "an Application without the annotation takes the default")
	assert.False(t, followsLatest(t, map[string]string{oam.AnnotationAutoUpdate: "false"}), "an Application that opts out")
	assert.False(t, followsLatest(t, map[string]string{oam.AnnotationPublishVersion: "alpha"}), "an Application pinned with publishVersion")

	setDefaultAutoUpdate(t, false)
	assert.False(t, followsLatest(t, nil), "the default off")
}

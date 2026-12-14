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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
)

// The controller compares a stored revision's spec with the one it computed using
// apiequality.Semantic.DeepEqual (FinalizeAndApplyAppRevision), as controller-runtime's
// CreateOrUpdate compares whole objects. That comparison panics on any unexported field, so the
// reason a compressed spec could not be decoded must be held in an exported one; an undecodable
// spec then compares unequal to a decoded one, which writes the computed revision back.
func TestSpecsCompareSemantically(t *testing.T) {
	undecodable := `{"spec":{"compression":{"type":"zstd","data":"!!"}}}`

	var rev, sameRev, badRev ApplicationRevision
	rev.Spec.Application.Name = "app"
	sameRev.Spec.Application.Name = "app"
	require.NoError(t, json.Unmarshal([]byte(undecodable), &badRev))
	require.Error(t, badRev.Spec.DecodeError())
	require.NotPanics(t, func() {
		require.True(t, apiequality.Semantic.DeepEqual(rev.Spec, sameRev.Spec))
		require.False(t, apiequality.Semantic.DeepEqual(rev.Spec, badRev.Spec))
		require.True(t, apiequality.Semantic.DeepEqual(badRev.Spec, *badRev.Spec.DeepCopy()))
		require.True(t, apiequality.Semantic.DeepEqual(&rev, rev.DeepCopy()))
		// Specs that differ only in the reason compare unequal.
		cp := badRev.Spec.DeepCopy()
		cp.UndecodedReason = ""
		require.False(t, apiequality.Semantic.DeepEqual(badRev.Spec, *cp))
	})

	var rt, sameRT, badRT ResourceTracker
	rt.Spec.Type = ResourceTrackerTypeRoot
	sameRT.Spec.Type = ResourceTrackerTypeRoot
	require.NoError(t, json.Unmarshal([]byte(undecodable), &badRT))
	require.Error(t, badRT.Spec.DecodeError())
	require.NotPanics(t, func() {
		require.True(t, apiequality.Semantic.DeepEqual(rt.Spec, sameRT.Spec))
		require.False(t, apiequality.Semantic.DeepEqual(rt.Spec, badRT.Spec))
		require.True(t, apiequality.Semantic.DeepEqual(&rt, rt.DeepCopy()))
		cp := badRT.Spec.DeepCopy()
		cp.UndecodedReason = ""
		require.False(t, apiequality.Semantic.DeepEqual(badRT.Spec, *cp))
	})

	// Through the pointer, so the custom MarshalJSON is the one tested.
	b, err := json.Marshal(&badRev.Spec)
	require.NoError(t, err)
	require.NotContains(t, string(b), "cannot", "the reason is never serialized")
	b, err = json.Marshal(&badRT.Spec)
	require.NoError(t, err)
	require.NotContains(t, string(b), "cannot", "the reason is never serialized")
}

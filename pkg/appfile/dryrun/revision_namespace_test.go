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

package dryrun

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
)

// A revision recorded before its workflow step definitions were kept in it, whose embedded
// Application carries no namespace, replayed while the step's definition lives only in the
// namespace the revision belongs to.
func TestRevisionReplayResolvesDefinitionsInItsOwnNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	stepDef := &v1beta1.WorkflowStepDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "team-step", Namespace: "team"},
		Spec:       v1beta1.WorkflowStepDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {}"}}},
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stepDef).Build()
	rev := &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "team"},
		Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
			Application: v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "app"},
				Spec: v1beta1.ApplicationSpec{Workflow: &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{
					WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "step", Type: "team-step"},
				}}}},
			},
		}},
	}
	parser := appfile.NewApplicationParser(cli)

	t.Run("live-diff against a revision", func(t *testing.T) {
		_, err := generateManifestFromAppRevision(context.Background(), parser, rev.DeepCopy())
		require.NoError(t, err)
	})

	t.Run("renderless diff of two revisions", func(t *testing.T) {
		opt := &LiveDiffOption{Parser: parser}
		entry, err := opt.RenderlessDiff(context.Background(), LiveDiffObject{ApplicationRevision: rev.DeepCopy()}, LiveDiffObject{ApplicationRevision: rev.DeepCopy()})
		require.NoError(t, err)
		require.NotContains(t, fmt.Sprintf("%+v", entry.Diffs), "failed to get workflow step definition")
	})
}

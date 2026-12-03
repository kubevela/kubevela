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

package mods

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// cdDefinition is a minimal CUE definition of kind defType, with labels.
func cdDefinition(name, defType, labels string) string {
	attributes := "{}"
	if defType == "component" {
		attributes = `{workload: type: "autodetects.core.oam.dev"}`
	}
	return fmt.Sprintf(`%q: {
	type: %q
	description: "the %s definition"
	labels: {%s}
	attributes: %s
}
template: {
	parameter: {
		// +usage=a value
		value: *"x" | string
	}
}
`, name, defType, name, labels, attributes)
}

// Each generator leaves out a deprecated definition and keeps a current one.
func TestReferenceDocsLeaveOutDeprecatedDefinitions(t *testing.T) {
	external := cuex.EnableExternalPackageForDefaultCompiler
	cuex.EnableExternalPackageForDefaultCompiler = false
	t.Cleanup(func() { cuex.EnableExternalPackageForDefaultCompiler = external })
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).Build()
	singleton.KubeClient.Set(cli)

	for _, tc := range []struct {
		defType string
		dirs    *[]string
		gen     func(context.Context, common.Args, Options)
	}{
		{"component", &ComponentDefDirs, ComponentDef},
		{"trait", &TraitDefDirs, TraitDef},
		{"policy", &PolicyDefDirs, PolicyDef},
		{"workflow-step", &WorkflowDefDirs, WorkflowDef},
	} {
		t.Run(tc.defType, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "current.cue"), []byte(cdDefinition("current", tc.defType, "")), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "retiring.cue"),
				[]byte(cdDefinition("retiring", tc.defType, fmt.Sprintf("%q: \"true\"", oam.LabelDefinitionDeprecated))), 0o600))
			previous := *tc.dirs
			*tc.dirs = []string{dir}
			t.Cleanup(func() { *tc.dirs = previous })

			out := filepath.Join(t.TempDir(), "references.md")
			args := common.Args{}
			args.SetClient(cli)
			tc.gen(context.Background(), args, Options{Path: out})

			doc, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Contains(t, string(doc), "current")
			assert.NotContains(t, string(doc), "retiring")
		})
	}
}

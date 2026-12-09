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

package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
)

// fakeRender renders each component it is given, except "bad", which the sandbox refuses, and
// returns one policy object per call that names the components it saw.
func fakeRender(calls *[][]string) renderFunc {
	return func(_ context.Context, app *v1beta1.Application) ([]*types.ComponentManifest, []*unstructured.Unstructured, error) {
		var names []string
		var comps []*types.ComponentManifest
		for _, c := range app.Spec.Components {
			if c.Name == "bad" {
				return nil, nil, errors.New(velacuex.SandboxDenied + ": vela/http")
			}
			names = append(names, c.Name)
			comps = append(comps, &types.ComponentManifest{Name: c.Name})
		}
		*calls = append(*calls, names)
		pol := &unstructured.Unstructured{Object: map[string]interface{}{}}
		pol.SetName("saw")
		pol.SetAnnotations(map[string]string{"components": joinNames(names)})
		return comps, []*unstructured.Unstructured{pol}, nil
	}
}

func joinNames(n []string) string {
	out := ""
	for i, s := range n {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func appWith(names ...string) *v1beta1.Application {
	app := &v1beta1.Application{}
	for _, n := range names {
		app.Spec.Components = append(app.Spec.Components, common.ApplicationComponent{Name: n})
	}
	return app
}

// Policies read every component's output, so in the per-component fallback they are rendered
// with every component that rendered, never with one alone.
func TestRenderEachRendersPoliciesWithEveryRenderedComponent(t *testing.T) {
	var calls [][]string
	comps, policies, notRendered, err := renderEach(context.Background(), fakeRender(&calls), appWith("a", "bad", "b"))
	require.NoError(t, err)
	require.Len(t, comps, 2)
	require.Contains(t, notRendered, "bad")
	require.Len(t, policies, 1)
	require.Equal(t, "a,b", policies[0].GetAnnotations()["components"])
}

func TestRenderEachReturnsNoPoliciesWhenNothingElseRendered(t *testing.T) {
	var calls [][]string
	_, policies, notRendered, err := renderEach(context.Background(), fakeRender(&calls), appWith("bad"))
	require.NoError(t, err)
	require.Contains(t, notRendered, "bad")
	require.Empty(t, policies)
}

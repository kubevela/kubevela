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

package cuetest

import (
	"context"
	"encoding/json"
	"fmt"

	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	appctrl "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// RenderedApplicationPolicy is what an Application-scoped policy did.
type RenderedApplicationPolicy struct {
	Enabled bool
	// Output is what the template emitted.
	Output map[string]any
	// Application is the Application with the output applied: its metadata
	// and spec.
	Application map[string]any
	Calls       []Call
}

// scopedPolicies are what an Application-scoped policy compiles with: the
// controller's compiler for it, and that compiler's packages. As in a render,
// every side-effecting function is mocked.
type scopedPolicies struct {
	compiler  *singleton.Singleton[*upstreamcuex.Compiler]
	providers *providerSet
}

func newScopedPolicies(compiler *singleton.Singleton[*upstreamcuex.Compiler], packages func() []cuexruntime.Package) scopedPolicies {
	return scopedPolicies{compiler: compiler, providers: &providerSet{
		packages: packages,
		unmockable: map[string]string{
			"vela/base64": "has no side effects",
			"vela/cue":    "has no side effects",
			"vela/util":   "has no side effects",
		},
		unmatched: workloadProviders.unmatched,
	}}
}

var (
	platformPolicies = newScopedPolicies(velacuex.PlatformPolicyCompiler, velacuex.PlatformPolicyPackages)
	tenantPolicies   = newScopedPolicies(velacuex.TenantPolicyCompiler, velacuex.TenantPolicyPackages)
)

// scopedPoliciesIn picks by the definition's namespace, as
// velacuex.ApplicationPolicyCompilerFor does.
func scopedPoliciesIn(namespace string) scopedPolicies {
	if renderscope.TierOf(namespace) == renderscope.TierPlatform {
		return platformPolicies
	}
	return tenantPolicies
}

// RenderApplicationPolicy renders an Application-scoped policy definition
// through the controller's own RenderApplicationPolicy: given the
// Application's identity from the context and its spec from in.Spec, with
// the policy's output applied as the next policy would see it.
func RenderApplicationPolicy(s Subject, in Input) (*RenderedApplicationPolicy, error) {
	if s.Kind != KindApplicationPolicy {
		return nil, fmt.Errorf("%q is a %s definition, not an Application-scoped policy", s.Name, s.Kind)
	}
	def := &v1beta1.PolicyDefinition{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(definitionObject(s).Object, def); err != nil {
		return nil, fmt.Errorf("reading the definition: %w", err)
	}
	policies := scopedPoliciesIn(def.Namespace)
	rec := &recorder{}
	pkgs, err := policies.providers.wrap(in.Mocks, rec)
	if err != nil {
		return nil, err
	}
	if err := requireOffline(); err != nil {
		return nil, err
	}
	real := policies.compiler.Get()
	policies.compiler.Set(upstreamcuex.NewCompilerWithInternalPackages(pkgs...))
	defer policies.compiler.Set(real)

	c := in.Context
	app := application(c)
	if in.Spec != nil {
		raw, err := json.Marshal(in.Spec)
		if err != nil {
			return nil, fmt.Errorf("spec: %w", err)
		}
		if err := json.Unmarshal(raw, &app.Spec); err != nil {
			return nil, fmt.Errorf("spec: %w", err)
		}
	}
	ctx := context.Background()
	if c.Custom != nil {
		ctx = context.WithValue(ctx, oam.PolicyAdditionalContextKey, c.Custom)
	}
	props, err := rawJSON(in.Parameter)
	if err != nil {
		return nil, err
	}
	restoreVersion := useClusterVersion(c.ClusterVersion)
	defer restoreVersion()

	out, result, err := appctrl.RenderApplicationPolicy(ctx, fake.NewClientBuilder().Build(), appctrl.ApplicationPolicyRender{
		App:         app,
		AppRevision: or(c.AppRevision, app.Name+"-v1"),
		Policy:      v1beta1.AppPolicy{Name: or(c.PolicyName, "test-policy"), Type: s.Name, Properties: props},
		Definition:  def,
		Version: &v1beta1.PolicyVersionMetadata{
			DefinitionRevisionName: c.PolicyRevisionName,
			Revision:               c.PolicyRevision,
			RevisionHash:           c.PolicyRevisionHash,
		},
	})
	if err != nil {
		return nil, err
	}
	r := &RenderedApplicationPolicy{Enabled: result.Enabled, Calls: rec.calls}
	if r.Output, err = toMap(result.Transforms); err != nil {
		return nil, fmt.Errorf("reading the output: %w", err)
	}
	if r.Application, err = toMap(map[string]any{
		"metadata": map[string]any{"name": out.Name, "namespace": out.Namespace, "labels": out.Labels, "annotations": out.Annotations},
		"spec":     out.Spec,
	}); err != nil {
		return nil, fmt.Errorf("reading the Application: %w", err)
	}
	return r, nil
}

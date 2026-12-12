/*
 Copyright 2021. The KubeVela Authors.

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

package utils

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	upstreamcuex "github.com/kubevela/pkg/cue/cuex"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueErrors "cuelang.org/go/cue/errors"
	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/core"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// ContextRegex to match '**: reference "context" not found'
var ContextRegex = `^.+:\sreference\s\"context\"\snot\sfound$`

// ValidateDefinitionRevision validate whether definition will modify the immutable object definitionRevision
func ValidateDefinitionRevision(ctx context.Context, cli client.Client, def runtime.Object, defRevNamespacedName types.NamespacedName) error {
	if errs := validation.IsQualifiedName(defRevNamespacedName.Name); len(errs) != 0 {
		return errors.Errorf("invalid definitionRevision name %s:%s", defRevNamespacedName.Name, strings.Join(errs, ","))
	}
	defRev := new(v1beta1.DefinitionRevision)
	if err := cli.Get(ctx, defRevNamespacedName, defRev); err != nil {
		return client.IgnoreNotFound(err)
	}

	newRev, _, err := core.GatherRevisionInfo(def)
	if err != nil {
		return err
	}
	if defRev.Spec.RevisionHash != newRev.Spec.RevisionHash {
		return errors.New("the definition's spec is different with existing definitionRevision's spec")
	}
	if !core.DeepEqualDefRevision(defRev, newRev) {
		return errors.New("the definition's spec is different with existing definitionRevision's spec")
	}
	return nil
}

// ValidateCueTemplate validate cueTemplate
func ValidateCueTemplate(cueTemplate string) error {
	val := cuecontext.New().CompileString(cueTemplate)
	if e := checkError(val.Err()); e != nil {
		return e
	}
	err := val.Validate(cue.Final())
	return checkError(err)
}

// ValidateCuexTemplate validate cueTemplate with CueX for types utilising it.
// Uses WorkloadCompiler so that templates referencing internal provider
// packages (e.g. "vela/helm") parse during admission validation.
//
// The compile runs under helm.WithDryRun so that any provider package that
// honors the dry-run signal short-circuits to a side-effect-free path.
// Without this, a ComponentDefinition whose CUE supplies fully concrete
// arguments to helm.#Render could trigger a real chart fetch and helm
// install during admission.
func ValidateCuexTemplate(ctx context.Context, cueTemplate string) error {
	if err := velacuex.CheckWorkloadTemplate(cueTemplate); err != nil {
		return err
	}
	val, err := CompileCuexTemplate(ctx, cueTemplate)
	if err != nil {
		return err
	}
	return ValidateCompiledCuexTemplate(val)
}

// CompileCuexTemplate compiles cueTemplate exactly as ValidateCuexTemplate
// does, against the workload compiler with provider functions left unresolved,
// and returns the value instead of a verdict. A caller that runs more than one
// check against a template compiles it once here, then hands the value to
// ValidateCompiledCuexTemplate and to its own checks.
func CompileCuexTemplate(ctx context.Context, cueTemplate string) (cue.Value, error) {
	ctx = helm.WithDryRun(ctx)
	return velacuex.WorkloadCompiler.Get().CompileStringWithOptions(ctx, cueTemplate, upstreamcuex.DisableResolveProviderFunctions{})
}

// CompilePolicyTemplate compiles a PolicyDefinition template the way
// CompileCuexTemplate compiles a component's, with provider functions left
// unresolved, but against the compiler that renders a policy of the given
// scope installed in namespace. It returns the value instead of a verdict: a
// caller that runs more than one check against a template compiles it once
// here, then hands the value to ValidateCompiledCuexTemplate and to its own
// checks.
func CompilePolicyTemplate(ctx context.Context, scope v1beta1.PolicyScope, namespace, cueTemplate string) (cue.Value, error) {
	if err := checkPolicyTemplate(ctx, scope, namespace, cueTemplate); err != nil {
		return cue.Value{}, err
	}
	ctx = helm.WithDryRun(ctx)
	return policyCompiler(ctx, scope, namespace).CompileStringWithOptions(ctx, cueTemplate, upstreamcuex.DisableResolveProviderFunctions{})
}

// CompileOpenPolicyTemplate is CompilePolicyTemplate with the fields a render
// supplies, context and parameter, opened. A template that reads context does
// not compile on its own, so this is what its parameter declaration is read
// from.
func CompileOpenPolicyTemplate(ctx context.Context, scope v1beta1.PolicyScope, namespace, cueTemplate string) (cue.Value, error) {
	return CompilePolicyTemplate(ctx, scope, namespace, cueTemplate+"\ncontext: _\nparameter: _\n")
}

// policyCompiler returns the compiler a PolicyDefinition of the given scope,
// installed in namespace, is rendered with, so admission checks the template
// against the packages render will offer it.
//
// A default-scope policy is parsed into a component and rendered by the
// workload engine with WorkloadCompiler. Any other scope is rendered in
// application_policies.go: in the system definition namespace with the
// platform policy packages (cluster reads, guarded http), anywhere else with
// the tenant policy packages (reads confined to the Application's namespace
// and read grants).
func policyCompiler(ctx context.Context, scope v1beta1.PolicyScope, namespace string) *upstreamcuex.Compiler {
	if scope == v1beta1.DefaultScope {
		return velacuex.WorkloadCompiler.Get()
	}
	return velacuex.ApplicationPolicyCompilerFor(ctx, namespace)
}

// checkPolicyTemplate refuses what the policy's compiler does not offer.
func checkPolicyTemplate(ctx context.Context, scope v1beta1.PolicyScope, namespace, cueTemplate string) error {
	if scope == v1beta1.DefaultScope {
		return velacuex.CheckWorkloadTemplate(cueTemplate)
	}
	if renderscope.TierOf(namespace) == renderscope.TierPlatform {
		return velacuex.CheckPlatformPolicyTemplate(ctx, cueTemplate)
	}
	if err := velacuex.CheckWorkloadTemplate(cueTemplate); err != nil {
		return err
	}
	return velacuex.CheckTenantPolicyTemplate(cueTemplate)
}

// ValidateCompiledCuexTemplate is ValidateCuexTemplate for a value already
// produced by CompileCuexTemplate or CompilePolicyTemplate.
func ValidateCompiledCuexTemplate(val cue.Value) error {
	if e := checkError(val.Err()); e != nil {
		return e
	}
	return checkError(val.Validate(cue.Final()))
}

func checkError(err error) error {
	re := regexp.MustCompile(ContextRegex)
	if err != nil {
		// ignore context not found and uninstantiated parameter expressions
		for _, e := range cueErrors.Errors(err) {
			if re.MatchString(e.Error()) {
				continue
			}
			format, _ := e.Msg()
			if format == "cannot reference optional field: %s" ||
				strings.HasPrefix(format, "incomplete ") ||
				strings.Contains(e.Error(), "non-concrete value") ||
				strings.Contains(e.Error(), "must be concrete") {
				continue
			}
			return cueErrors.New(e.Error())
		}
	}
	return nil
}

// ValidateSemanticVersion validates if a Definition's version includes all of
// major,minor & patch version values.
func ValidateSemanticVersion(version string) error {
	if version != "" {
		versionParts := strings.Split(version, ".")
		if len(versionParts) != 3 {
			return errors.New("Not a valid version")
		}

		for _, versionPart := range versionParts {
			if _, err := strconv.Atoi(versionPart); err != nil {
				return errors.New("Not a valid version")
			}
		}
	}
	return nil
}

// ValidateMultipleDefVersionsNotPresent validates that both Name Annotation Revision and Spec.Version are not present
func ValidateMultipleDefVersionsNotPresent(version, revisionName, objectType string) error {
	if version != "" && revisionName != "" {
		return fmt.Errorf("%s has both spec.version and revision name annotation. Only one can be present", objectType)
	}
	return nil
}

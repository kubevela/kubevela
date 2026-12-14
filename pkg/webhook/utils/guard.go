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

package utils

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"cuelang.org/go/cue/parser"
	cuev1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/definition/health"
	"github.com/oam-dev/kubevela/pkg/cue/script"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	workflowproviders "github.com/oam-dev/kubevela/pkg/workflow/providers"
)

// The Guard* functions bound a definition or ConfigTemplate admission's
// evaluation of submitted CUE.
//
// CUE evaluation can be neither cancelled nor memory-bounded in-process, and a
// sub-kilobyte template that doubles a value per field would take vela-core,
// and every controller in it, down with it. Each Guard* runs the validation
// its handler is about to run in a child process under subproc's memory and
// time budget. If the child is killed the guard returns the budget error and
// the handler refuses the request. If the child finishes, the guard returns
// nil and the handler goes on to its usual in-process validation, which
// repeats the same deterministic work and so is known to fit: its result,
// warnings and returned values are exactly what they were.
//
// A validation error in the child is not the guard's to report: it returns nil
// and the handler's own call reports it with its usual message.
//
// Every guarded validation compiles with DisableResolveProviderFunctions, so
// running it twice has no side effects.
//
// Until subproc.Enable is called (vela-core's main does), the guards return
// nil at once, so the CLI and tests that reach a handler spawn nothing.

const (
	opCuexTemplate         = "webhook/cuex-template"
	opInheritedTemplate    = "webhook/inherited-template"
	opPolicyTemplate       = "webhook/policy-template"
	opSourceTemplate       = "webhook/source-template"
	opWorkflowStepTemplate = "webhook/workflow-step-template"
	opConfigTemplate       = "webhook/config-template"
	opApplicationRender    = "webhook/application-render"
	opKStatusPolicy        = "webhook/kstatus-policy"

	// slotApplication is the child slot Application renders take turns in.
	// Applications are written by tenants and definitions and ConfigTemplates
	// by administrators, so each has a slot of its own (subproc.RegisterInSlot):
	// a tenant that keeps the Application slot busy delays other Application
	// writes, never a definition write, and the reverse. The definition ops
	// share subproc.DefaultSlot. Two slots let two children run at once, so
	// the render budget leaves room for both (childrenMemory). A Helm
	// post-render template, also written by whoever writes the Application,
	// takes turns in the same slot (subproc.ApplicationSlot).
	slotApplication = subproc.ApplicationSlot
)

// guardPayload is what a guarded op needs: the template and the inputs its
// validation takes besides.
type guardPayload struct {
	Template  string              `json:"template"`
	Name      string              `json:"name,omitempty"`
	Ancestors []level             `json:"ancestors,omitempty"`
	Surface   surface             `json:"surface,omitempty"`
	AlsoRead  []string            `json:"alsoRead,omitempty"`
	Scope     v1beta1.PolicyScope `json:"scope,omitempty"`
	// Namespace is the namespace a PolicyDefinition is installed in, which
	// picks the packages its render offers.
	Namespace string `json:"namespace,omitempty"`
	// Externals are the external CUE packages of the op's compiler in the
	// parent that its templates import (importedExternals). The child cannot
	// list them (it has no cluster access, and must
	// not make requests), and without them a template importing one would
	// fail fast in the child and then be evaluated unbounded in-process.
	Externals []externalPackage `json:"externals,omitempty"`
	// App is an Application's render, for opApplicationRender.
	App *appRender `json:"app,omitempty"`
}

// level and surface carry inherit.Level and inherit.Surface, which have no
// JSON tags of their own.
type level struct {
	Name     string `json:"name"`
	Template string `json:"template"`
}

type surface struct {
	Kind   string   `json:"kind,omitempty"`
	Fields []string `json:"fields,omitempty"`
}

// externalPackage is an external CUE package's CUE, without its provider:
// provider functions are not resolved during validation.
type externalPackage struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Templates []string `json:"templates"`
}

type guardedOp struct {
	// compiler is the compiler the validation uses, whose external packages
	// are carried to the child.
	compiler func(p *guardPayload) *upstreamcuex.Compiler
	validate func(ctx context.Context, p *guardPayload) error
}

func workloadCompiler(*guardPayload) *upstreamcuex.Compiler { return velacuex.WorkloadCompiler.Get() }

var guardedOps = map[string]guardedOp{
	opCuexTemplate: {
		compiler: workloadCompiler,
		validate: func(ctx context.Context, p *guardPayload) error { return ValidateCuexTemplate(ctx, p.Template) },
	},
	opInheritedTemplate: {
		compiler: workloadCompiler,
		validate: func(ctx context.Context, p *guardPayload) error {
			ancestors := make([]inherit.Level, 0, len(p.Ancestors))
			for _, a := range p.Ancestors {
				ancestors = append(ancestors, inherit.Level{Name: a.Name, Template: a.Template})
			}
			s := inherit.Surface{Kind: p.Surface.Kind, Fields: p.Surface.Fields}
			_, err := ValidateInheritedTemplate(ctx, p.Name, p.Template, ancestors, s, p.AlsoRead...)
			return err
		},
	},
	opPolicyTemplate: {
		// Only the compiler's external packages are read from it, which are the
		// same whether or not the render is sandboxed.
		compiler: func(p *guardPayload) *upstreamcuex.Compiler {
			return policyCompiler(context.Background(), p.Scope, p.Namespace)
		},
		validate: func(ctx context.Context, p *guardPayload) error {
			val, err := CompilePolicyTemplate(ctx, p.Scope, p.Namespace, p.Template)
			if err != nil {
				return err
			}
			if err := ValidateCompiledCuexTemplate(val); err != nil {
				return err
			}
			// The handler compiles the opened template too when the plain one
			// is in error (validateNoRequiredParameters).
			if val.Err() != nil {
				opened, err := CompileOpenPolicyTemplate(ctx, p.Scope, p.Namespace, p.Template)
				if err != nil {
					return err
				}
				return opened.Validate()
			}
			return nil
		},
	},
	opSourceTemplate: {
		compiler: func(*guardPayload) *upstreamcuex.Compiler { return velacuex.SourceCompiler.Get() },
		validate: func(ctx context.Context, p *guardPayload) error { return ValidateSourceTemplate(ctx, p.Template) },
	},
	opWorkflowStepTemplate: {
		compiler: func(*guardPayload) *upstreamcuex.Compiler { return workflowproviders.DefaultCompiler.Get() },
		validate: func(ctx context.Context, p *guardPayload) error {
			return ValidateWorkflowStepCuexTemplate(ctx, p.Template)
		},
	},
	opConfigTemplate: {
		compiler: func(*guardPayload) *upstreamcuex.Compiler { return velacuex.ConfigCompiler.Get() },
		validate: func(ctx context.Context, p *guardPayload) error {
			v, err := script.CUE(p.Template).ParseToValueWithCueX(ctx)
			if err != nil {
				return err
			}
			// The handler reads parts of the value; validating all of it
			// covers whatever it reads.
			return v.Validate()
		},
	},
	opApplicationRender: {
		compiler: workloadCompiler,
		validate: func(ctx context.Context, p *guardPayload) error { return renderApplication(ctx, p.App) },
	},
	// A health policy's literal kstatus blocks, evaluated with plain CUE: no
	// compiler, so no external packages.
	opKStatusPolicy: {
		compiler: func(*guardPayload) *upstreamcuex.Compiler { return nil },
		validate: func(_ context.Context, p *guardPayload) error { return health.ValidateKStatusPolicy(p.Template) },
	},
}

func init() {
	for name, op := range guardedOps {
		slot := subproc.DefaultSlot
		if name == opApplicationRender {
			slot = slotApplication
		}
		// Every guarded op is deterministic in its payload: the template, the
		// inputs its validation takes and the external packages it may import
		// are all carried in it, provider functions are not resolved, and the
		// child reads nothing else (no cluster, no clock). So a success is
		// remembered and the same payload again, such as a definition
		// re-applied unchanged by a GitOps sync or an Application re-applied
		// as it is, spawns no child. That covers the Application render too:
		// it renders only what the payload carries.
		subproc.RegisterWith(name, subproc.Options{Slot: slot, Deterministic: true}, childOp(op))
	}
}

// GuardCuexTemplate guards ValidateCuexTemplate.
func GuardCuexTemplate(ctx context.Context, cueTemplate string) error {
	return guard(ctx, opCuexTemplate, guardPayload{Template: cueTemplate})
}

// GuardInheritedTemplate guards ValidateInheritedTemplate.
func GuardInheritedTemplate(ctx context.Context, name, template string, ancestors []inherit.Level, s inherit.Surface, alsoRead ...string) error {
	p := guardPayload{
		Template: template, Name: name, AlsoRead: alsoRead,
		Surface: surface{Kind: s.Kind, Fields: s.Fields},
	}
	for _, a := range ancestors {
		p.Ancestors = append(p.Ancestors, level{Name: a.Name, Template: a.Template})
	}
	return guard(ctx, opInheritedTemplate, p)
}

// GuardPolicyTemplate guards CompilePolicyTemplate and the validation a
// PolicyDefinition's handler runs on its result.
func GuardPolicyTemplate(ctx context.Context, scope v1beta1.PolicyScope, namespace, cueTemplate string) error {
	return guard(ctx, opPolicyTemplate, guardPayload{Template: cueTemplate, Scope: scope, Namespace: namespace})
}

// GuardSourceTemplate guards ValidateSourceTemplate.
func GuardSourceTemplate(ctx context.Context, cueTemplate string) error {
	return guard(ctx, opSourceTemplate, guardPayload{Template: cueTemplate})
}

// GuardWorkflowStepTemplate guards ValidateWorkflowStepCuexTemplate.
func GuardWorkflowStepTemplate(ctx context.Context, cueTemplate string) error {
	return guard(ctx, opWorkflowStepTemplate, guardPayload{Template: cueTemplate})
}

// GuardConfigTemplate guards a ConfigTemplate's script.CUE.ParseToValueWithCueX
// and the reads its handler makes of the value.
func GuardConfigTemplate(ctx context.Context, cueTemplate string) error {
	return guard(ctx, opConfigTemplate, guardPayload{Template: cueTemplate})
}

func guard(ctx context.Context, op string, p guardPayload) error {
	if !subproc.Enabled() {
		return nil
	}
	payload, err := encodeGuard(op, p)
	if err != nil {
		return err
	}
	return runGuard(ctx, op, payload)
}

// encodeGuard is the child's payload for op on p, the external packages its
// compiler has included.
func encodeGuard(op string, p guardPayload) ([]byte, error) {
	p.Externals = importedExternals(externalsOf(guardedOps[op].compiler(&p)), p.templates())
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("cannot encode the template for bounded evaluation: %w", err)
	}
	return payload, nil
}

// runGuard runs op on payload in the child. An error the validation itself
// returned is left to the handler's own call.
func runGuard(ctx context.Context, op string, payload []byte) error {
	err := subproc.Run(ctx, op, payload, subproc.DefaultLimits())
	var opErr *subproc.OpError
	if errors.As(err, &opErr) {
		return nil
	}
	return err
}

// templates are the CUE sources the op evaluates, whose imports decide which
// external packages the child needs.
func (p *guardPayload) templates() []string {
	out := []string{p.Template}
	levels := func(ls []level) {
		for _, l := range ls {
			out = append(out, l.Template)
		}
	}
	levels(p.Ancestors)
	if p.App != nil {
		for _, c := range p.App.Components {
			out = append(out, c.Template)
			levels(c.Ancestors)
			for _, tr := range c.Traits {
				out = append(out, tr.Template)
				levels(tr.Ancestors)
			}
		}
		for _, t := range p.App.SourceTemplates {
			out = append(out, t)
		}
	}
	return out
}

// importedExternals returns the packages of pkgs that templates import,
// directly or through another of pkgs. Sending the child every package the
// compiler holds would cost each guarded request the encoding and hashing of
// all of them, and a set past the child's request limit would refuse every
// guarded admission. If any imports cannot be read, it returns all of pkgs:
// a missing package would let a template fail fast in the child and then run
// unbounded in-process.
func importedExternals(pkgs []externalPackage, templates []string) []externalPackage {
	if len(pkgs) == 0 {
		return nil
	}
	byPath := map[string][]int{}
	for i, pkg := range pkgs {
		byPath[pkg.Path] = append(byPath[pkg.Path], i)
	}
	wanted := map[string]bool{}
	var queue []string
	read := func(src string) bool {
		f, err := parser.ParseFile("", src, parser.ImportsOnly)
		if err != nil {
			return false
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return false
			}
			// "path:name" names the package within path.
			path, _, _ = strings.Cut(path, ":")
			if !wanted[path] {
				wanted[path] = true
				queue = append(queue, path)
			}
		}
		return true
	}
	for _, t := range templates {
		if !read(t) {
			return pkgs
		}
	}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		for _, i := range byPath[path] {
			for _, t := range pkgs[i].Templates {
				if !read(t) {
					return pkgs
				}
			}
		}
	}
	var out []externalPackage
	for _, pkg := range pkgs {
		if wanted[pkg.Path] {
			out = append(out, pkg)
		}
	}
	return out
}

// evaluateIsolated runs op in the child and returns its outcome, the op's own
// error included, for a validation whose result is all the handler needs: the
// handler then does not repeat it in-process.
func evaluateIsolated(ctx context.Context, op string, p guardPayload) error {
	p.Externals = importedExternals(externalsOf(guardedOps[op].compiler(&p)), p.templates())
	payload, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("cannot encode the template for bounded evaluation: %w", err)
	}
	return subproc.Run(ctx, op, payload, subproc.DefaultLimits())
}

func externalsOf(compiler *upstreamcuex.Compiler) []externalPackage {
	if compiler == nil || compiler.PackageManager == nil || compiler.Externals == nil {
		return nil
	}
	var out []externalPackage
	for _, pkg := range compiler.Externals.Values() {
		out = append(out, externalPackage{Name: pkg.GetName(), Path: pkg.GetPath(), Templates: pkg.GetTemplates()})
	}
	return out
}

// childOp is the child side of op: it decodes the payload, gives the op's
// compiler the parent's external packages and runs the validation.
func childOp(op guardedOp) func([]byte) error {
	return func(raw []byte) error {
		var p guardPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("malformed payload: %w", err)
		}
		prepareChildCompilers()
		if err := addExternals(op.compiler(&p), p.Externals); err != nil {
			return err
		}
		return op.validate(context.Background(), &p)
	}
}

var prepareChildOnce sync.Once

// prepareChildCompilers configures the compiler singletons in a child before
// any is built. A child runs no flag parsing, and with the defaults the
// compilers would list external packages from the cluster: the child has no
// credentials and must make no requests, and gets the packages from its
// payload instead. The upstream default compiler gets the guarded vela/http,
// as vela-core's own does (CUEConfig.SyncToCUEGlobals).
func prepareChildCompilers() {
	prepareChildOnce.Do(func() {
		upstreamcuex.EnableExternalPackageForDefaultCompiler = false
		upstreamcuex.EnableExternalPackageWatchForDefaultCompiler = false
		velacuex.GuardDefaultCompiler()
	})
}

func addExternals(compiler *upstreamcuex.Compiler, pkgs []externalPackage) error {
	for i, p := range pkgs {
		templates := make(map[string]string, len(p.Templates))
		for j, t := range p.Templates {
			templates[fmt.Sprintf("%d.cue", j)] = t
		}
		// No provider: validation never resolves provider functions.
		pkg, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
			ObjectMeta: metav1.ObjectMeta{Name: p.Name},
			Spec:       cuev1alpha1.PackageSpec{Path: p.Path, Templates: templates},
		})
		if err != nil {
			return fmt.Errorf("external package %s: %w", p.Name, err)
		}
		compiler.Externals.Set(fmt.Sprintf("external://admission/%d", i), pkg)
	}
	return nil
}

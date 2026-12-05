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

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// The Guard* functions bound a definition admission's evaluation of submitted
// CUE.
//
// CUE evaluation can be neither cancelled nor memory-bounded in-process, and a
// sub-kilobyte template that doubles a value per field would take vela-core,
// and every controller in it, down with it. Each Guard* runs the validation
// its handler is about to run in a child process under subproc's memory and
// time budget. If the child is killed the guard returns the budget error and
// the handler refuses the request. If the child finishes, the guard returns
// nil and the handler goes on to its usual in-process validation, which
// repeats the same deterministic evaluation and so is known to fit: its result
// and messages are exactly what they were.
//
// A validation error in the child is not the guard's to report: it returns nil
// and the handler's own call reports it with its usual message.
//
// The child never has side effects. ValidateCuexTemplate compiles with the
// default compiler and resolves provider functions; the child's op compiles
// the same template with the same packages but with
// DisableResolveProviderFunctions, so no provider (vela/http, vela/kube) is
// called from it. ValidateCueTemplate uses plain CUE, which has no providers.
//
// Until subproc.Enable is called (vela-core's main does), the guards return
// nil at once, so the CLI and tests that reach a handler spawn nothing.

const (
	opCuexTemplate = "webhook/cuex-template"
	opCueTemplate  = "webhook/cue-template"
	// opApplicationRender is GuardApplication's (guard_application.go).
	opApplicationRender = "webhook/application-render"

	// slotApplication is the child slot Application renders take turns in.
	// Applications are written by tenants and definitions by administrators,
	// so each has a slot of its own (subproc.RegisterInSlot): a tenant that
	// keeps the Application slot busy delays other Application writes, never a
	// definition write, and the reverse. The definition ops share
	// subproc.DefaultSlot. Two slots let two children run at once, so the
	// render budget leaves room for both (childrenMemory).
	slotApplication = "webhook/application"
)

// guardPayload is what a guarded op needs: the template, and the external CUE
// packages of the parent's compiler.
type guardPayload struct {
	Template string `json:"template"`
	// Externals are the external CUE packages of the op's compiler in the
	// parent that its templates import (importedExternals). The child cannot
	// list them (it has no cluster access, and must
	// not make requests), and without them a template importing one would
	// fail fast in the child and then be evaluated unbounded in-process.
	Externals []externalPackage `json:"externals,omitempty"`
	// App is an Application's render, for opApplicationRender.
	App *appRender `json:"app,omitempty"`
}

// externalPackage is an external CUE package's CUE, without its provider:
// provider functions are not resolved in the child.
type externalPackage struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Templates []string `json:"templates"`
}

type guardedOp struct {
	// compiler is the compiler the validation uses, whose external packages
	// are carried to the child; nil for plain CUE.
	compiler func() *upstreamcuex.Compiler
	validate func(ctx context.Context, p *guardPayload) error
}

func defaultCompiler() *upstreamcuex.Compiler { return upstreamcuex.DefaultCompiler.Get() }

var guardedOps = map[string]guardedOp{
	opCuexTemplate: {
		compiler: defaultCompiler,
		validate: func(ctx context.Context, p *guardPayload) error {
			return validateCuexTemplateWithoutProviders(ctx, p.Template)
		},
	},
	opCueTemplate: {
		validate: func(_ context.Context, p *guardPayload) error { return ValidateCueTemplate(p.Template) },
	},
	opApplicationRender: {
		compiler: defaultCompiler,
		validate: func(ctx context.Context, p *guardPayload) error { return renderApplication(ctx, p.App) },
	},
}

// validateCuexTemplateWithoutProviders is ValidateCuexTemplate with provider
// functions left unresolved, which is all the child may do.
func validateCuexTemplateWithoutProviders(ctx context.Context, cueTemplate string) error {
	val, err := upstreamcuex.DefaultCompiler.Get().CompileStringWithOptions(ctx, cueTemplate, upstreamcuex.DisableResolveProviderFunctions{})
	if err != nil {
		return err
	}
	if e := checkError(val.Err()); e != nil {
		return e
	}
	return checkError(val.Validate())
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

// GuardCueTemplate guards ValidateCueTemplate.
func GuardCueTemplate(ctx context.Context, cueTemplate string) error {
	return guard(ctx, opCueTemplate, guardPayload{Template: cueTemplate})
}

func guard(ctx context.Context, op string, p guardPayload) error {
	if !subproc.Enabled() {
		return nil
	}
	payload, err := encodeGuard(op, p)
	if err != nil {
		return err
	}
	err = subproc.Run(ctx, op, payload, subproc.DefaultLimits())
	var opErr *subproc.OpError
	if errors.As(err, &opErr) {
		return nil
	}
	return err
}

// encodeGuard is the child's payload for op on p, with the external packages
// of its compiler that p's templates import.
func encodeGuard(op string, p guardPayload) ([]byte, error) {
	if compiler := guardedOps[op].compiler; compiler != nil {
		p.Externals = importedExternals(externalsOf(compiler()), p.templates())
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("cannot encode the template for bounded evaluation: %w", err)
	}
	return payload, nil
}

// templates are the CUE sources the op evaluates, whose imports decide which
// external packages the child needs.
func (p *guardPayload) templates() []string {
	out := []string{p.Template}
	if p.App != nil {
		for _, c := range p.App.Components {
			out = append(out, c.Template)
			for _, tr := range c.Traits {
				out = append(out, tr.Template)
			}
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
		if op.compiler != nil {
			prepareChildCompilers()
			if err := addExternals(op.compiler(), p.Externals); err != nil {
				return err
			}
		}
		return op.validate(context.Background(), &p)
	}
}

var prepareChildOnce sync.Once

// prepareChildCompilers configures the default compiler in a child before it
// is built. A child runs no flag parsing, and with the defaults the compiler
// would list external packages from the cluster: the child has no credentials
// and must make no requests, and gets the packages from its payload instead.
// It gets the guarded vela/http, as vela-core's own default compiler does
// (server.go), so its packages match the parent's.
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
		// No provider: the child never resolves provider functions.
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

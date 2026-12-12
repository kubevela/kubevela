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
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	cuev1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// expensiveTemplates are sub-kilobyte templates whose evaluation grows
// exponentially.
//
// Doubling a string costs memory under either CUE evaluator. Doubling a list
// or a struct is shared structure under evalv3, where validating it stays
// cheap, but is copied under evalv2, which the chart selects with
// CUE_EXPERIMENT=evalv3=0; those cases are judged under evalv2 only.
var expensiveTemplates = map[string]struct {
	template   string
	evalv2Only bool
}{
	"doubling string": {template: doublingString},
	"doubling list":   {template: doubling(func(prev string) string { return "[" + prev + ", " + prev + "]" }), evalv2Only: true},
	"doubling struct": {template: doubling(func(prev string) string { return "{l: " + prev + ", r: " + prev + "}" }), evalv2Only: true},
	"nested comprehension": {template: `L: [for i, _ in [0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0] {i}]
out: [for a in L for b in L for c in L for d in L for e in L for f in L {a + b + c + d + e + f}]
`},
}

var doublingString = doubling(func(prev string) string { return prev + " + " + prev })

func doubling(next func(prev string) string) string {
	var b strings.Builder
	b.WriteString("a0: \"x\"\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "a%d: %s\n", i, next(fmt.Sprintf("a%d", i-1)))
	}
	return b.String()
}

// guardBudget is what the guard tests run with: enough for a real template,
// small and quick enough not to load a shared machine.
var guardBudget = subproc.Limits{Memory: 128 << 20, Timeout: 2 * time.Second}

func enableGuard(t *testing.T) {
	t.Helper()
	prev := subproc.SetEnabled(true)
	prevLimits := subproc.DefaultLimits()
	subproc.SetDefaultLimits(guardBudget)
	// A success another test left remembered would let a guard return without
	// a child, and a test of slots or bursts would then test nothing.
	subproc.ForgetResultsForTest()
	t.Cleanup(func() {
		subproc.SetEnabled(prev)
		subproc.SetDefaultLimits(prevLimits)
	})
}

const okComponent = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: context.name
	spec: replicas: parameter.replicas
}
parameter: replicas: *1 | int
`

func guards() map[string]func(ctx context.Context, tmpl string) error {
	return map[string]func(ctx context.Context, tmpl string) error{
		"component/trait": GuardCuexTemplate,
		"policy default scope": func(ctx context.Context, tmpl string) error {
			return GuardPolicyTemplate(ctx, v1beta1.DefaultScope, oam.SystemDefinitionNamespace, tmpl)
		},
		"policy application scope": func(ctx context.Context, tmpl string) error {
			return GuardPolicyTemplate(ctx, v1beta1.ApplicationScope, oam.SystemDefinitionNamespace, tmpl)
		},
	}
}

func TestGuardsDenyExpensiveTemplates(t *testing.T) {
	enableGuard(t)
	for _, evaluator := range []string{"default", "evalv3=0"} {
		for gname, guard := range guards() {
			for tname, tc := range expensiveTemplates {
				if tc.evalv2Only && evaluator == "default" {
					continue
				}
				t.Run(evaluator+"/"+gname+"/"+tname, func(t *testing.T) {
					if evaluator != "default" {
						// The child takes CUE_* from the parent's environment.
						t.Setenv("CUE_EXPERIMENT", evaluator)
					}
					if len(tc.template) > 1024 {
						t.Fatalf("template is %d bytes, want sub-kilobyte", len(tc.template))
					}
					start := time.Now()
					err := guard(context.Background(), tc.template)
					var budget *subproc.ErrBudgetExceeded
					if !errors.As(err, &budget) {
						t.Fatalf("want ErrBudgetExceeded, got %v", err)
					}
					// Well under the API server's 10s webhook timeout.
					if d := time.Since(start); d > guardBudget.Timeout+time.Second {
						t.Fatalf("denial took %s", d)
					}
				})
			}
		}
	}
}

func TestGuardsAdmitNormalTemplates(t *testing.T) {
	enableGuard(t)
	for gname, guard := range guards() {
		t.Run(gname, func(t *testing.T) {
			if err := guard(context.Background(), okComponent); err != nil {
				t.Fatalf("normal template refused: %v", err)
			}
		})
	}
}

// A template the op itself rejects is not the guard's to refuse: the handler's
// in-process validation reports it with its usual message.
func TestGuardLeavesInvalidTemplatesToTheHandler(t *testing.T) {
	enableGuard(t)
	for gname, guard := range guards() {
		t.Run(gname, func(t *testing.T) {
			if err := guard(context.Background(), "output: hello: world\n"); err != nil {
				t.Fatalf("guard refused an invalid template itself: %v", err)
			}
		})
	}
}

func TestGuardDisabledSpawnsNothing(t *testing.T) {
	prev := subproc.SetEnabled(false)
	defer subproc.SetEnabled(prev)
	start := time.Now()
	for _, guard := range guards() {
		if err := guard(context.Background(), doublingString); err != nil {
			t.Fatalf("disabled guard returned %v", err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("disabled guards took %s", d)
	}
}

// The child must see the external packages the parent's compiler has, or a
// template importing one fails fast in the child and is then evaluated in full,
// unbounded, in-process.
func TestGuardCarriesExternalPackages(t *testing.T) {
	enableGuard(t)
	ext, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: "guard-test-ext", Namespace: "vela-system"},
		Spec: cuev1alpha1.PackageSpec{
			Path:      "ext/guardtest",
			Templates: map[string]string{"seed.cue": "package guardtest\n#Seed: \"x\"\n"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const id = "external://vela-system/guard-test-ext"
	compiler := velacuex.WorkloadCompiler.Get()
	compiler.Externals.Set(id, ext)
	t.Cleanup(func() { compiler.Externals.Del(id) })

	cheap := "import \"ext/guardtest\"\nseed: guardtest.#Seed\n"
	if err := ValidateCuexTemplate(context.Background(), cheap); err != nil {
		t.Fatalf("in-process validation of the import: %v", err)
	}
	if err := GuardCuexTemplate(context.Background(), cheap); err != nil {
		t.Fatalf("cheap template importing an external package: %v", err)
	}
	expensive := strings.Replace(doublingString, `a0: "x"`, "a0: guardtest.#Seed", 1)
	err = GuardCuexTemplate(context.Background(), "import \"ext/guardtest\"\n"+expensive)
	var budget *subproc.ErrBudgetExceeded
	if !errors.As(err, &budget) {
		t.Fatalf("expensive template importing an external package: want ErrBudgetExceeded, got %v", err)
	}
}

// The child payload carries only the external packages the templates import,
// directly or through another external package, not every package the
// administrator installed.
func TestGuardCarriesOnlyImportedExternalPackages(t *testing.T) {
	enableGuard(t)
	compiler := velacuex.WorkloadCompiler.Get()
	for name, spec := range map[string]cuev1alpha1.PackageSpec{
		"guard-test-a": {Path: "ext/guarda", Templates: map[string]string{"a.cue": "package guarda\nimport b \"ext/guardb\"\n#A: b.#B\n"}},
		"guard-test-b": {Path: "ext/guardb", Templates: map[string]string{"b.cue": "package guardb\n#B: \"x\"\n"}},
		"guard-test-c": {Path: "ext/guardc", Templates: map[string]string{"c.cue": "package guardc\n#C: \"x\"\n"}},
	} {
		ext, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system"}, Spec: spec})
		require.NoError(t, err)
		id := "external://vela-system/" + name
		compiler.Externals.Set(id, ext)
		t.Cleanup(func() { compiler.Externals.Del(id) })
	}
	carried := func(template string) []string {
		raw, err := encodeGuard(opCuexTemplate, guardPayload{Template: template})
		require.NoError(t, err)
		var p guardPayload
		require.NoError(t, json.Unmarshal(raw, &p))
		var paths []string
		for _, e := range p.Externals {
			paths = append(paths, e.Path)
		}
		sort.Strings(paths)
		return paths
	}
	require.Empty(t, carried(okComponent), "a template that imports nothing")
	importsA := "import a \"ext/guarda\"\nseed: a.#A\n"
	// A package another carried one imports is carried too.
	require.Equal(t, []string{"ext/guarda", "ext/guardb"}, carried(importsA))
	require.Equal(t, []string{"ext/guardc"}, carried("import \"ext/guardc:guardc\"\nseed: guardc.#C\n"))
	importsC := "import \"ext/guardc\"\n"
	require.Equal(t, []string{"ext/guardc"}, carried(importsC+"seed: guardc.#C\n"))
	// What it carries is enough for the child.
	require.NoError(t, GuardCuexTemplate(context.Background(), importsC+"seed: guardc.#C\n"))
	expensive := strings.Replace(doublingString, `a0: "x"`, "a0: guardc.#C", 1)
	var budget *subproc.ErrBudgetExceeded
	require.ErrorAs(t, GuardCuexTemplate(context.Background(), importsC+expensive), &budget)
}

// One child runs at a time (subproc.MaxConcurrent), so a burst of definition
// writes queues for it. A burst of cheap ones, each under the API server's
// default 10s webhook timeout, is all admitted, and in far less than one time
// budget per validation: a request is refused as busy only if the slot is
// still taken when its own deadline comes, and waiting for the slot does not
// eat into the time its evaluation gets.
func TestGuardBurstOfCheapTemplates(t *testing.T) {
	enableGuard(t)
	const (
		burst          = 50
		webhookTimeout = 10 * time.Second
	)
	errs := make(chan error, burst)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), webhookTimeout)
			defer cancel()
			errs <- GuardCuexTemplate(ctx, okComponent)
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(errs)
	refused := 0
	for err := range errs {
		if err != nil {
			refused++
			t.Errorf("cheap template refused in a burst: %v", err)
		}
	}
	t.Logf("burst of %d cheap validations took %s (%s each, one at a time); %d refused",
		burst, elapsed, elapsed/burst, refused)
	if elapsed > webhookTimeout {
		t.Fatalf("burst took %s, over one webhook timeout (%s)", elapsed, webhookTimeout)
	}
}

// opHoldApplicationSlot sleeps in the Application slot, so a test can hold it
// for as long as it likes. Registered in init, so the child has it too.
const opHoldApplicationSlot = "test/hold-application-slot"

func init() {
	subproc.RegisterInSlot(slotApplication, opHoldApplicationSlot, func([]byte) error {
		time.Sleep(time.Hour)
		return nil
	})
}

// holdApplicationSlot keeps the Application child slot taken until the test
// ends.
func holdApplicationSlot(t *testing.T) {
	t.Helper()
	// A deadline of its own: without one, Run assumes the default request
	// deadline and the hold child is killed after about 10s.
	ctx, release := context.WithTimeout(context.Background(), time.Hour)
	before := subproc.Spawns()
	held := make(chan error, 1)
	go func() {
		held <- subproc.Run(ctx, opHoldApplicationSlot, nil, subproc.Limits{Memory: 256 << 20, Timeout: time.Hour})
	}()
	require.Eventually(t, func() bool { return subproc.Spawns() > before }, 5*time.Second, 5*time.Millisecond)
	t.Cleanup(func() {
		release()
		// Still held when released, not ended early for some budget.
		require.ErrorIs(t, <-held, context.Canceled)
	})
}

// Application guards and definition guards have a child slot each: a tenant's
// Application render holding its slot does not keep a definition write, made
// by an administrator, waiting for it.
func TestGuardSlotsAreSeparate(t *testing.T) {
	enableGuard(t)
	holdApplicationSlot(t)
	for name, g := range guards() {
		// A deadline that leaves a second to wait for a slot.
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		before := subproc.Spawns()
		start := time.Now()
		err := g(ctx, okComponent)
		cancel()
		require.NoError(t, err, "%s waited for the Application slot", name)
		require.Less(t, time.Since(start), time.Second, name)
		// It really ran a child in its own slot, not a remembered success.
		require.Equal(t, before+1, subproc.Spawns(), name)
		subproc.ForgetResultsForTest()
	}
}

// A guard that passed a template passes it again without a child: definitions
// are re-applied unchanged all the time (GitOps syncs, keep.sh, addon
// upgrades). One that refused it is refused again, for a while, without one.
func TestGuardRemembersPasses(t *testing.T) {
	enableGuard(t)
	stamp := "\n// " + t.Name() + " " + time.Now().String() + "\n"
	// A template each validation accepts: only a success is remembered.
	for name, g := range guards() {
		t.Run(name, func(t *testing.T) {
			unique := okComponent + stamp
			before := subproc.Spawns()
			require.NoError(t, g(context.Background(), unique))
			require.Equal(t, before+1, subproc.Spawns(), "first evaluation")
			require.NoError(t, g(context.Background(), unique))
			require.Equal(t, before+1, subproc.Spawns(), "the same template again spawned a child")
		})
	}
	// A tenant repeating an over-budget template costs one child, not one per
	// request (subproc's refusalTTL); the refusal reads the same.
	t.Run("a refusal is refused again without a child", func(t *testing.T) {
		subproc.ForgetResultsForTest()
		before := subproc.Spawns()
		var first error
		for i := 0; i < 3; i++ {
			var budget *subproc.ErrBudgetExceeded
			err := GuardCuexTemplate(context.Background(), doublingString)
			require.ErrorAs(t, err, &budget)
			if i == 0 {
				first = err
			}
			require.Equal(t, first.Error(), err.Error())
		}
		require.Equal(t, before+1, subproc.Spawns())
	})
}

// A policy template the plain compile leaves in error (it reads context) is
// compiled again with context opened by the handler (validateNoRequiredParameters),
// so the guard does that compile too: here only the opened one is expensive.
func TestGuardPolicyTemplateCoversTheOpenedCompile(t *testing.T) {
	enableGuard(t)
	gated := "parameter: {}\n_c: context & {mode: \"a\"}\nif _c.mode == \"a\" {\n" + doublingString + "}\n"
	for _, scope := range []v1beta1.PolicyScope{v1beta1.DefaultScope, v1beta1.ApplicationScope} {
		plain, err := CompilePolicyTemplate(context.Background(), scope, oam.SystemDefinitionNamespace, gated)
		require.NoError(t, err)
		require.Error(t, plain.Err(), "the plain compile reads context")
		require.NoError(t, ValidateCompiledCuexTemplate(plain), "the handler goes on to the opened compile")
		var budget *subproc.ErrBudgetExceeded
		require.ErrorAs(t, GuardPolicyTemplate(context.Background(), scope, oam.SystemDefinitionNamespace, gated), &budget, string(scope))
	}
}

// The child does not see the controller's flags, so its system definition
// namespace is the default whatever the parent runs with. The parent decides
// whether a PolicyDefinition is platform or tenant tier, and the child
// compiles it for that tier: vela/http only for a platform policy.
func TestGuardPolicyTemplateCompilesForTheParentsTier(t *testing.T) {
	const usesHTTP = "import \"vela/http\"\nparameter: {}\n_use: http.#Do\n"
	defaultSystemNamespace := oam.SystemDefinitionNamespace
	t.Cleanup(func() { oam.SystemDefinitionNamespace = defaultSystemNamespace })

	// The parent runs with a system definition namespace of its own.
	oam.SystemDefinitionNamespace = "platform-defs"
	platform := policyPayload(v1beta1.ApplicationScope, "platform-defs", usesHTTP)
	tenant := policyPayload(v1beta1.ApplicationScope, "team-a", usesHTTP)
	tenantNamedLikeDefault := policyPayload(v1beta1.ApplicationScope, defaultSystemNamespace, usesHTTP)

	// The child has the default.
	oam.SystemDefinitionNamespace = defaultSystemNamespace
	validate := guardedOps[opPolicyTemplate].validate
	require.NoError(t, validate(context.Background(), &platform), "platform policy in the parent's system namespace")
	require.Error(t, validate(context.Background(), &tenant), "tenant policy")
	require.Error(t, validate(context.Background(), &tenantNamedLikeDefault),
		"a policy in the child's default system namespace that is not the parent's")
}

// A vela-system Application-scoped PolicyDefinition that imports a vela-system
// Package is admitted, and the child sees the Package (the platform policy
// compiler loads them, as the workload compiler does). Outside vela-system the
// import is refused with the reason, not CUE's "builtin package undefined".
func TestGuardPolicyTemplateWithSystemPackage(t *testing.T) {
	enableGuard(t)
	ext, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: "strutil", Namespace: "vela-system"},
		Spec: cuev1alpha1.PackageSpec{
			Path:      "kit42/strutil",
			Templates: map[string]string{"main.cue": "package strutil\n#Seed: \"x\"\n"},
		},
	})
	require.NoError(t, err)
	const id = "external://vela-system/strutil"
	for _, c := range []*upstreamcuex.Compiler{velacuex.WorkloadCompiler.Get(), velacuex.PlatformPolicyCompiler.Get()} {
		c.Externals.Set(id, ext)
	}
	t.Cleanup(func() {
		velacuex.WorkloadCompiler.Get().Externals.Del(id)
		velacuex.PlatformPolicyCompiler.Get().Externals.Del(id)
	})

	cheap := "import \"kit42/strutil\"\nparameter: {}\nseed: strutil.#Seed\n"
	_, err = CompilePolicyTemplate(context.Background(), v1beta1.ApplicationScope, "vela-system", cheap)
	require.NoError(t, err, "in-process compile in vela-system")
	require.NoError(t, GuardPolicyTemplate(context.Background(), v1beta1.ApplicationScope, "vela-system", cheap), "the child compiles it")
	expensive := strings.Replace(doublingString, `a0: "x"`, "a0: strutil.#Seed", 1)
	err = GuardPolicyTemplate(context.Background(), v1beta1.ApplicationScope, "vela-system", "import \"kit42/strutil\"\n"+expensive)
	var budget *subproc.ErrBudgetExceeded
	require.True(t, errors.As(err, &budget), "expensive policy importing a Package: want ErrBudgetExceeded, got %v", err)

	_, err = CompilePolicyTemplate(context.Background(), v1beta1.ApplicationScope, "team-a", cheap)
	require.ErrorContains(t, err, `import "kit42/strutil" is Package vela-system/strutil`)
	require.ErrorContains(t, err, "only to policies installed in vela-system")
	require.NotContains(t, err.Error(), "builtin package")
}

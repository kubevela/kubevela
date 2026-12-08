/*
Copyright 2021 The KubeVela Authors.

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

package appfile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

// TypeReferenceError is a type reference that names no usable definition, as
// opposed to a definition that could not be read.
type TypeReferenceError struct {
	err error
}

func (e *TypeReferenceError) Error() string { return e.err.Error() }

func (e *TypeReferenceError) Unwrap() error { return e.err }

// IsTypeReferenceError reports whether err is, or wraps, a TypeReferenceError.
func IsTypeReferenceError(err error) bool {
	var ref *TypeReferenceError
	return errors.As(err, &ref)
}

func refusef(format string, args ...any) error {
	return &TypeReferenceError{err: fmt.Errorf(format, args...)}
}

// parseTypeRef parses a component type string into its KEP-2.20 shape (1 or 3)
// and identity fields. Two-segment strings are always invalid.
//
// Form 1: "bucket"         → form=1, name="bucket"
// Form 3: "s3/v1/bucket"   → form=3, crate="s3", apiVersion="v1", name="bucket"
func parseTypeRef(typeName string) (form int, crate, apiVersion, name string, err error) {
	parts := strings.Split(typeName, "/")
	switch len(parts) {
	case 1:
		return 1, "", "", parts[0], nil
	case 2:
		return 0, "", "", "", refusef("type %q has two segments; write a definition name, or <crate>/<line>/<name>", typeName)
	case 3:
		if !naming.IsValidAPIVersion(parts[1]) {
			return 0, "", "", "", refusef(
				"type %q: %q is not a line; a line is v<N>, v<N>alpha<N> or v<N>beta<N>, as v1, v1alpha1, v2beta2",
				typeName, parts[1])
		}
		if parts[0] == "" || parts[2] == "" {
			return 0, "", "", "", refusef("type %q: the crate and name must not be empty; write <crate>/<line>/<name>", typeName)
		}
		if base, pin, pinned := strings.Cut(parts[2], "@"); pinned {
			switch {
			case base == "":
				return 0, "", "", "", refusef("type %q: the crate and name must not be empty; write <crate>/<line>/<name>", typeName)
			case !oam.AllowCrateRevisionPins:
				return 0, "", "", "", refusef("type %q pins a revision of a crate type: %s/%s/%s names API line %s, "+
					"and the crate's version is set by the Application that installs it; write %s/%s/%s",
					typeName, parts[0], parts[1], base, parts[1], parts[0], parts[1], base)
			case len(pin) < 2 || pin[0] != 'v':
				return 0, "", "", "", refusef("type %q: %q is not a revision pin; write %s/%s/%s@v<n>",
					typeName, pin, parts[0], parts[1], base)
			}
		}
		return 3, parts[0], parts[1], parts[2], nil
	default:
		return 0, "", "", "", refusef("type %q has %d segments; write a definition name, or <crate>/<line>/<name>", typeName, len(parts))
	}
}

// ResolveCrateType translates a KEP-2.20 Form 1/3 type string to the
// installed Kubernetes definition name; see ResolveType.
func ResolveCrateType(ctx context.Context, cli client.Reader, typeName string, capType types.CapType) (string, error) {
	r, err := ResolveType(ctx, cli, typeName, capType)
	return r.Name, err
}

// Resolution is the definition a type an Application names resolves to.
type Resolution struct {
	// Name is the definition's installed name.
	Name string
	// ReplacedBy is set when an unpinned type is resolved to a definition
	// that declares it replaces it, whether or not a definition of the type's
	// name is installed: the replacing definition as Applications name it, its
	// name or <crate>/<line>/<name>.
	ReplacedBy string
}

// ResolveType translates a KEP-2.20 Form 1/3 type string to the installed
// Kubernetes definition name. A type not pinned to a revision resolves to the
// one definition of the same kind that replaces it, if any, even while a
// definition of its own name is installed (see resolveReplaced). A name that
// matches nothing is returned as is, for the caller's own lookup to report.
func ResolveType(ctx context.Context, cli client.Reader, typeName string, capType types.CapType) (Resolution, error) {
	form, crateName, apiVersion, name, err := parseTypeRef(typeName)
	if err != nil {
		return Resolution{}, err
	}
	switch form {
	case 3:
		return resolveForm3(ctx, cli, typeName, crateName, apiVersion, name, capType)
	default:
		return resolveForm1(ctx, cli, typeName, name, capType)
	}
}

// resolveForm3 derives the installed name from the three segments and, when a
// definition exists under it, checks that its whole identity agrees: spec.crate,
// spec.apiVersion, the full-name annotation and the identity labels. The object
// name alone cannot tell a/v1/b-v1-c from a-v1-b/v1/c.
func resolveForm3(ctx context.Context, cli client.Reader, typeName, crateName, apiVersion, name string, capType types.CapType) (Resolution, error) {
	derived := naming.DefinitionName(crateName, apiVersion, name)
	if r, ok, err := resolveReplaced(ctx, cli, typeName, capType); err != nil || ok {
		return r, err
	}
	// A component type also loads a WorkloadDefinition of the derived name, so
	// each kind it can load is held to the identity.
	for _, ct := range claimTypes(capType) {
		obj := definitionObjectFor(ct)
		err := oamutil.GetDefinition(ctx, cli, obj, derived)
		if err == nil {
			r, err := form3Identity(obj, typeName, derived, crateName, apiVersion, name)
			if err != nil {
				return r, err
			}
			return r, appliedByCrateApplication(ctx, cli, obj, typeName, derived, crateName, apiVersion)
		}
		if !apierrors.IsNotFound(err) {
			return Resolution{}, err
		}
	}
	if err := refuseUnlabelledClaim(ctx, cli, typeName, capType); err != nil {
		return Resolution{}, err
	}
	return Resolution{Name: derived}, nil
}

// form3Identity accepts obj, found under the name derived from a Form 3
// reference, only when its crate identity is the one the reference names.
func form3Identity(obj client.Object, typeName, derived, crateName, apiVersion, name string) (Resolution, error) {
	gotCrate, gotAPIVersion := definitionIdentity(obj)
	if gotCrate == "" {
		return Resolution{}, refusef("type %q: definition %q is not in a crate (no spec.crate)", typeName, derived)
	}
	short, err := naming.CheckStamp(naming.StampFrom(gotCrate, gotAPIVersion, obj.GetName(), obj.GetLabels(), obj.GetAnnotations()))
	if err != nil {
		return Resolution{}, refusef("type %q: definition %q has an inconsistent crate identity: %w", typeName, derived, err)
	}
	if gotCrate != crateName || gotAPIVersion != apiVersion || short != name {
		return Resolution{}, refusef("type %q names definition %q, which is %s/%s/%s", typeName, derived, gotCrate, gotAPIVersion, short)
	}
	return Resolution{Name: derived}, nil
}

// appliedByCrateApplication accepts obj, a definition stamped with crateName,
// when the crate has no crate Application, or when that Application applied
// it in a line it records: the stamp alone is anyone's to write. A crate
// Application that records no lines is checked for who applied it only. A crate's
// definitions are counted by the same rule in crate list and describe.
func appliedByCrateApplication(ctx context.Context, cli client.Reader, obj client.Object, typeName, derived, crateName, apiVersion string) error {
	owner := naming.OwnedApplicationName(crateName)
	app := &v1beta1.Application{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: owner}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	labels := obj.GetLabels()
	recorded := true
	// Deprecated: a crate Application written by 1.12.0-alpha.3 records no
	// lines, so only who applied the definition is checked; removed in v1.13.
	if raw, ok := app.Annotations[types.AnnoCrateLines]; ok {
		var lines map[string]bool
		_ = json.Unmarshal([]byte(raw), &lines)
		_, recorded = lines[apiVersion]
	}
	if labels[oam.LabelAppName] != owner || labels[oam.LabelAppNamespace] != types.DefaultKubeVelaNS || !recorded {
		return refusef("type %q: definition %q is stamped with crate %q, but its crate Application %q did not apply it", typeName, derived, crateName, owner)
	}
	return nil
}

// resolveForm1 resolves a bare name to the definition replacing it, if one
// does and the name is not pinned, even while a definition of that name is
// installed. Otherwise it resolves by exact name only, and only to a
// definition outside any crate; when nothing has that name, crate-backed
// definitions with that short name are listed in the error as Form 3
// references, never resolved to.
func resolveForm1(ctx context.Context, cli client.Reader, typeName, name string, capType types.CapType) (Resolution, error) {
	if r, ok, err := resolveReplaced(ctx, cli, typeName, capType); err != nil || ok {
		return r, err
	}
	obj := definitionObjectFor(capType)
	if err := oamutil.GetDefinition(ctx, cli, obj, name); err == nil {
		if crateName := definitionCrate(obj); crateName != "" {
			return Resolution{}, refusef(
				"type %q resolves to crate-backed definition %q (spec.crate=%q); write <crate>/<line>/<name>",
				typeName, name, crateName)
		}
		return Resolution{Name: typeName}, nil
	} else if !apierrors.IsNotFound(err) {
		return Resolution{}, err
	}
	if err := refuseUnlabelledClaim(ctx, cli, typeName, capType); err != nil {
		return Resolution{}, err
	}

	refs, err := crateReferencesNamed(ctx, cli, capType, name)
	if err != nil {
		// The search only adds a hint; without it the caller reports the
		// not-found as it would for any missing definition.
		klog.V(4).InfoS("crate label search failed", "type", typeName, "err", err)
		return Resolution{Name: typeName}, nil
	}
	if len(refs) == 0 {
		return Resolution{Name: typeName}, nil
	}
	return Resolution{}, CrateNameRefusal(typeName, refs)
}

// CrateNameRefusal is the refusal of a bare name that names no definition but
// is the short name of the crate-backed definitions refs lists, as Form 3
// references.
func CrateNameRefusal(name string, refs []string) error {
	return refusef(
		"no definition named %q; crate-backed definitions of that name: %s; write <crate>/<line>/<name>",
		name, strings.Join(refs, ", "))
}

// CrateNameHint is CrateNameRefusal for a bare name that matches no
// definition, listing the crate-backed definitions of capTypes with that short
// name. It is nil when there are none or the search fails. It searches the
// namespace in ctx and vela-system.
func CrateNameHint(ctx context.Context, cli client.Reader, name string, capTypes ...types.CapType) error {
	if strings.Contains(name, "/") {
		return nil
	}
	var all []string
	for _, capType := range capTypes {
		refs, err := crateReferencesNamed(ctx, cli, capType, name)
		if err != nil {
			return nil //nolint:nilerr // the search only adds a hint to the caller's own not-found
		}
		for _, ref := range refs {
			if !slices.Contains(all, ref) {
				all = append(all, ref)
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
	sort.Strings(all)
	return CrateNameRefusal(name, all)
}

// crateReferencesNamed lists, as sorted Form 3 references, the crate-backed
// definitions with short name name in the app namespace and vela-system.
func crateReferencesNamed(ctx context.Context, cli client.Reader, capType types.CapType, name string) ([]string, error) {
	appNs := oamutil.GetDefinitionNamespaceWithCtx(ctx)
	namespaces := []string{appNs}
	if appNs != oam.SystemDefinitionNamespace {
		namespaces = append(namespaces, oam.SystemDefinitionNamespace)
	}
	seen := map[string]bool{}
	var refs []string
	for _, ns := range namespaces {
		objs, err := listDefinitions(ctx, cli, capType,
			client.InNamespace(ns),
			client.MatchingLabels{types.LabelDefinitionName: naming.TruncateWithHash(name, naming.MaxLabelValueLen)},
			client.HasLabels{types.LabelDefinitionCrate})
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			l := o.GetLabels()
			ref := l[types.LabelDefinitionCrate] + "/" + l[types.LabelDefinitionCrateAPIVersion] + "/" + name
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
	}
	sort.Strings(refs)
	return refs, nil
}

// listDefinitions lists the definitions of capType matching opts.
func listDefinitions(ctx context.Context, cli client.Reader, capType types.CapType, opts ...client.ListOption) ([]client.Object, error) {
	var all []client.Object
	switch capType {
	case types.TypeComponentDefinition:
		l := &v1beta1.ComponentDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	case types.TypeWorkload:
		l := &v1beta1.WorkloadDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	case types.TypeTrait:
		l := &v1beta1.TraitDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	case types.TypePolicy:
		l := &v1beta1.PolicyDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	case types.TypeWorkflowStep:
		l := &v1beta1.WorkflowStepDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	case types.TypeSource:
		l := &v1beta1.SourceDefinitionList{}
		if err := cli.List(ctx, l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			all = append(all, &l.Items[i])
		}
	default:
		return nil, fmt.Errorf("unsupported capType %q for crate type resolution", capType)
	}
	return all, nil
}

// definitionObjectFor returns a zero-value typed object for the given capType,
// used by resolveForm1 when doing a plain GET to check for a legacy definition.
func definitionObjectFor(capType types.CapType) client.Object {
	switch capType {
	case types.TypeTrait:
		return new(v1beta1.TraitDefinition)
	case types.TypePolicy:
		return new(v1beta1.PolicyDefinition)
	case types.TypeWorkflowStep:
		return new(v1beta1.WorkflowStepDefinition)
	case types.TypeWorkload:
		return new(v1beta1.WorkloadDefinition)
	case types.TypeSource:
		return new(v1beta1.SourceDefinition)
	default:
		return new(v1beta1.ComponentDefinition)
	}
}

// crateGetter is implemented by every X-Definition kind that carries a
// crate identity, through its own GetCrate method. A new kind only needs
// that accessor, not a new case here.
type crateGetter interface {
	GetCrate() string
}

func definitionCrate(obj client.Object) string {
	if m, ok := obj.(crateGetter); ok {
		return m.GetCrate()
	}
	return ""
}

// crateIdentityGetter is implemented by every X-Definition kind that carries
// spec.crate and spec.apiVersion.
type crateIdentityGetter interface {
	crateGetter
	GetCrateAPIVersion() string
}

// definitionIdentity returns obj's spec.crate and spec.apiVersion, empty for
// a kind or definition outside any crate.
func definitionIdentity(obj client.Object) (string, string) {
	if m, ok := obj.(crateIdentityGetter); ok {
		return m.GetCrate(), m.GetCrateAPIVersion()
	}
	return "", ""
}

// GetTypeDefinition reads into obj the definition an Application type names,
// resolving a crate reference and reporting a missing Form 3 one in its terms.
func GetTypeDefinition(ctx context.Context, cli client.Reader, obj client.Object, typeName string, capType types.CapType, annotations map[string]string) error {
	resolved, err := ResolveCrateType(ctx, cli, typeName, capType)
	if err != nil {
		return err
	}
	if err := oamutil.GetCapabilityDefinition(ctx, cli, obj, resolved, annotations); err != nil {
		if apierrors.IsNotFound(err) {
			if missing := missingCrateDefinition(ctx, cli, typeName, capType); missing != nil {
				return missing
			}
		}
		return err
	}
	return nil
}

// DefinitionExists verifies that the resolved definition name exists in the app
// namespace or vela-system. Used by the webhook to catch Form 3 references
// where resolution is pure string math and does not touch the cluster.
func DefinitionExists(ctx context.Context, cli client.Reader, name string, capType types.CapType) error {
	obj := definitionObjectFor(capType)
	if err := oamutil.GetDefinition(ctx, cli, obj, name); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("definition %q not found: ensure the crate is installed", name)
		}
		return err
	}
	return nil
}

// crateKinds are the capability types whose definitions a crate can install.
var crateKinds = []types.CapType{
	types.TypeComponentDefinition, types.TypeTrait, types.TypePolicy, types.TypeWorkflowStep, types.TypeSource,
}

// missingCrateDefinition explains, in Form 3 terms, why the definition a Form 3
// reference names is not installed: the crate is not, the line is not, or the
// line has no definition of that kind and name. It is nil for any other
// reference, for one whose definition is installed, and when the crate's
// definitions cannot be listed.
func missingCrateDefinition(ctx context.Context, cli client.Reader, typeName string, capType types.CapType) error {
	form, crateName, apiVersion, name, err := parseTypeRef(typeName)
	if err != nil || form != 3 {
		return nil //nolint:nilerr // a reference that does not parse is refused by ResolveCrateType
	}
	name, _, _ = strings.Cut(name, "@")
	if capType == types.TypeWorkload {
		capType = types.TypeComponentDefinition
	}
	appNs := oamutil.GetDefinitionNamespaceWithCtx(ctx)
	namespaces := []string{appNs}
	if appNs != oam.SystemDefinitionNamespace {
		namespaces = append(namespaces, oam.SystemDefinitionNamespace)
	}
	lines := map[string]bool{}
	for _, kind := range crateKinds {
		for _, ns := range namespaces {
			objs, err := listDefinitions(ctx, cli, kind, client.InNamespace(ns),
				client.MatchingLabels{types.LabelDefinitionCrate: crateName})
			if err != nil {
				return nil //nolint:nilerr // without the listing the caller's own not-found stands
			}
			for _, o := range objs {
				lines[o.GetLabels()[types.LabelDefinitionCrateAPIVersion]] = true
				if kind == capType && o.GetLabels()[types.LabelDefinitionCrateAPIVersion] == apiVersion &&
					o.GetAnnotations()[types.AnnoDefinitionCrateFullName] == naming.FullName(crateName, apiVersion, name) {
					return nil
				}
			}
		}
	}
	switch {
	case len(lines) == 0:
		return refusef("no definition %s: crate %s is not installed", typeName, crateName)
	case !lines[apiVersion]:
		installed := make([]string, 0, len(lines))
		for l := range lines {
			installed = append(installed, l)
		}
		sort.Strings(installed)
		return refusef("no definition %s: crate %s has no line %s installed (installed: %s)",
			typeName, crateName, apiVersion, strings.Join(installed, ", "))
	default:
		return refusef("no definition %s: line %s of crate %s has no %s %s",
			typeName, apiVersion, crateName, capabilityWord(capType), name)
	}
}

// capabilityWord is how a message names a definition of capType.
func capabilityWord(capType types.CapType) string {
	switch capType {
	case types.TypeTrait:
		return "trait"
	case types.TypePolicy:
		return "policy"
	case types.TypeWorkflowStep:
		return "workflow step"
	case types.TypeSource:
		return "source"
	default:
		return "component"
	}
}

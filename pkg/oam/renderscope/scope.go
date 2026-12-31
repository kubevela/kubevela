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

// Package renderscope records who a render or a workflow step acts for, and
// which definition produced an object, so the checks that confine definitions
// installed outside the system definition namespace can tell them apart.
//
// A definition template is code an author in some namespace wrote. What it may
// reach depends on two things the template must never choose: the namespace of
// the hub Application it renders for, and the namespace the definition itself
// was installed in. Both travel in the Go context (With, From), which CUE
// cannot see.
//
// The provenance of a rendered object (the definition that produced it and the
// traits that may have patched it) is computed at render time in pkg/appfile
// (provenanceOf), from the definitions loaded for the render rather than from
// anything the template wrote, and checked there before placement. Stamp,
// AddPatcher, FromObject and Strip, which would carry it on the object as an
// annotation, are kept for later use and are not called yet.
package renderscope

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/kubevela/pkg/multicluster"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// Tier is the trust level of a definition, decided by where it is installed.
type Tier string

const (
	// TierPlatform is a definition installed in the system definition namespace
	// (vela-system by default). Only a cluster administrator can install one.
	TierPlatform Tier = "platform"
	// TierTenant is a definition installed in any other namespace, which anyone
	// able to create definitions in that namespace can write.
	TierTenant Tier = "tenant"
)

// TierOf returns the tier of a definition installed in namespace.
func TierOf(namespace string) Tier {
	if namespace == oam.SystemDefinitionNamespace {
		return TierPlatform
	}
	return TierTenant
}

// DefinitionRef names a definition.
type DefinitionRef struct {
	Kind      string `json:"kind,omitempty"`
	Name      string `json:"name,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// Origin is where an object was rendered to go, before any trait or policy
// patched it or placement moved it.
type Origin struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// Patcher is a definition that patched an object after it was rendered.
type Patcher struct {
	DefinitionRef `json:",inline"`
	Tier          Tier `json:"tier"`
}

// Provenance is which definition rendered an object, and which patched it.
type Provenance struct {
	Definition DefinitionRef `json:"definition"`
	Tier       Tier          `json:"tier"`
	Origin     Origin        `json:"origin"`
	PatchedBy  []Patcher     `json:"patchedBy,omitempty"`
}

// Scope is who a render or a workflow step acts for.
type Scope struct {
	// AppNamespace is the namespace of the hub Application. Reads are confined
	// to it unless the namespace being read grants access.
	AppNamespace string
	// Definition is the definition being rendered or the step being run, when
	// one is known. The read rule does not depend on it; the write rules do.
	Definition DefinitionRef
	// Tier is the tier of Definition.
	Tier Tier
	// Reader is, when it is not Definition, the definition whose template is
	// making the reads: a SourceDefinition resolved for Definition. The read
	// and write rules only name it in a refusal; RequirePlatform decides by it.
	Reader DefinitionRef
	// Placements are, for each managed cluster, the namespaces the
	// Application's topology places it into there. On that cluster they count
	// as the Application's own namespace. The hub is never listed: there the
	// Application's namespace is its own, wherever placement puts it.
	Placements map[string][]string
}

type scopeKey struct{}

// With records s in ctx. A later With replaces it.
func With(ctx context.Context, s Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// From returns the scope recorded in ctx.
func From(ctx context.Context) (Scope, bool) {
	if ctx == nil {
		return Scope{}, false
	}
	s, ok := ctx.Value(scopeKey{}).(Scope)
	return s, ok
}

// WithAppNamespace records appNamespace in ctx, keeping any definition already
// recorded. It is how the controller seeds a render before it knows which
// definition will run.
func WithAppNamespace(ctx context.Context, appNamespace string) context.Context {
	s, _ := From(ctx)
	s.AppNamespace = appNamespace
	return With(ctx, s)
}

// WithPlacements records, keeping the rest of the scope, the namespaces the
// Application's topology places it into on each managed cluster. Entries for
// the hub are ignored.
func WithPlacements(ctx context.Context, placements map[string][]string) context.Context {
	s, _ := From(ctx)
	s.Placements = map[string][]string{}
	for cluster, namespaces := range placements {
		if multicluster.IsLocal(cluster) {
			continue
		}
		s.Placements[cluster] = append([]string(nil), namespaces...)
	}
	return With(ctx, s)
}

// placedIn reports whether the Application's topology places it into
// namespace on the managed cluster. The system definition namespace and
// kube-* namespaces are its own there only when it is in that namespace on
// the hub.
func (s Scope) placedIn(cluster, namespace string) bool {
	if namespace != s.AppNamespace && (namespace == oam.SystemDefinitionNamespace || strings.HasPrefix(namespace, "kube-")) {
		return false
	}
	return namespace != "" && !multicluster.IsLocal(cluster) && slices.Contains(s.Placements[cluster], namespace)
}

// WithDefinition records def, and its tier, in ctx, keeping the Application
// namespace already recorded.
func WithDefinition(ctx context.Context, def DefinitionRef) context.Context {
	s, _ := From(ctx)
	s.Definition = def
	s.Tier = TierOf(def.Namespace)
	return With(ctx, s)
}

// WithReader records, keeping the rest of the scope, the definition whose
// template makes the reads that follow on behalf of the recorded definition,
// so a refusal names the one that made the read. A ctx with no scope is
// returned as it is: recording one would confine reads that are not.
func WithReader(ctx context.Context, reader DefinitionRef) context.Context {
	s, ok := From(ctx)
	if !ok {
		return ctx
	}
	s.Reader = reader
	return With(ctx, s)
}

// AnnotationProvenance carries an object's Provenance as JSON from the render
// to the checks before placement. Strip removes it before the object is
// applied, so it never reaches the cluster.
const AnnotationProvenance = "app.oam.dev/render-provenance"

// Stamp records p on obj, replacing anything a template wrote under the same
// key. Call it after the template output has been evaluated.
func Stamp(obj metav1.Object, p Provenance) {
	b, err := json.Marshal(p)
	if err != nil {
		return
	}
	ann := obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnotationProvenance] = string(b)
	obj.SetAnnotations(ann)
}

// AddPatcher records that p patched obj. An object with no provenance gets one
// that names no definition, which FromObject treats as tenant tier.
func AddPatcher(obj metav1.Object, p Patcher) {
	prov, _ := FromObject(obj)
	prov.PatchedBy = append(prov.PatchedBy, p)
	Stamp(obj, prov)
}

// FromObject returns the provenance stamped on obj. An object with none, or
// with one that does not parse, reports false and a tenant-tier provenance:
// the checks fail closed.
func FromObject(obj metav1.Object) (Provenance, bool) {
	raw, ok := obj.GetAnnotations()[AnnotationProvenance]
	if !ok {
		return Provenance{Tier: TierTenant}, false
	}
	var p Provenance
	if err := json.Unmarshal([]byte(raw), &p); err != nil || (p.Tier != TierPlatform && p.Tier != TierTenant) {
		return Provenance{Tier: TierTenant}, false
	}
	return p, true
}

// Strip removes the provenance annotation from obj.
func Strip(obj metav1.Object) {
	ann := obj.GetAnnotations()
	if _, ok := ann[AnnotationProvenance]; !ok {
		return
	}
	delete(ann, AnnotationProvenance)
	if len(ann) == 0 {
		ann = nil
	}
	obj.SetAnnotations(ann)
}

// Tenant reports whether p names any tenant-tier definition, as the renderer
// or as a patcher. One tenant patcher is enough for the tenant rules to apply.
func (p Provenance) Tenant() bool {
	if p.Tier != TierPlatform {
		return true
	}
	for _, pt := range p.PatchedBy {
		if pt.Tier != TierPlatform {
			return true
		}
	}
	return false
}

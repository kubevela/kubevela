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

// Package placement classifies objects as hub or runtime and builds the
// topology policies, override policies, and deploy steps that install each
// class. It does not know what a crate is. Callers name the tiers and pass
// the objects.
package placement

import (
	"fmt"
	"slices"
	"strings"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"

	v1alpha1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// HubSuffix ends the name of the hub group SplitAux splits from a tier.
const HubSuffix = "-hub"

// Group is the objects of one class split out of a single tier.
type Group struct {
	Name    string
	Class   string
	Objects []map[string]interface{}
}

// Topologies are the names of the topology policies the hub and runtime
// classes bind to.
type Topologies struct {
	Hub     string
	Runtime string
}

// Stage is one deploy step: the components it installs, all of one class,
// the override policy that selects them, and the steps it waits for.
type Stage struct {
	Step       string
	Override   string
	Class      string
	Components []string
	After      []string
}

// Validate checks an installer's placement request. A nil request is valid and
// means the installer did not ask. A set request names clusters or a
// clusterLabelSelector, not both. An empty selector is valid and matches every
// cluster. An empty cluster list is not, because TopologyProperties would drop it
// and the runtime class would land on the local cluster without saying so.
func Validate(p *v1alpha1.Placement) error {
	return ValidateField("placement", p)
}

// ValidateField is Validate for a request written under field, which is the
// subject of each error: a field name or a phrase such as "the policy".
func ValidateField(field string, p *v1alpha1.Placement) error {
	if p == nil {
		return nil
	}
	hasClusters, hasSelector := p.Clusters != nil, p.ClusterLabelSelector != nil
	switch {
	case hasClusters && hasSelector:
		return fmt.Errorf("%s must set clusters or clusterLabelSelector, not both", field)
	case !hasClusters && !hasSelector:
		return fmt.Errorf("%s must set clusters or clusterLabelSelector", field)
	case hasClusters && len(p.Clusters) == 0:
		return fmt.Errorf("%s must list at least one cluster in clusters", field)
	}
	if slices.ContainsFunc(p.Clusters, func(c string) bool { return strings.TrimSpace(c) == "" }) {
		return fmt.Errorf("%s must not list an empty cluster name", field)
	}
	return nil
}

// Class reads oam.AnnotationPlacement on obj, then the first non-empty inherited default.
// The caller passes defaults in precedence order (line, then crate). An
// absent marker with no default is runtime. Any other value is an error.
func Class(obj map[string]interface{}, inherited ...string) (string, error) {
	v, ok, err := annotation(obj)
	if err != nil {
		return "", err
	}
	if ok {
		return parseClass(v, obj)
	}
	for _, d := range inherited {
		if d == "" {
			continue
		}
		return parseClass(d, obj)
	}
	return oam.PlacementRuntime, nil
}

// Marked reports whether obj carries an explicit placement annotation.
// An absent annotation is not marked. An invalid value is an error.
func Marked(obj map[string]interface{}) (bool, error) {
	v, ok, err := annotation(obj)
	if err != nil || !ok {
		return false, err
	}
	if _, err = parseClass(v, obj); err != nil {
		return false, err
	}
	return true, nil
}

// SplitAux divides objects into the classes actually present, preserving
// source order inside each class. The runtime group keeps base as its name.
// The hub group is base plus "-hub". An empty input returns no groups.
func SplitAux(base string, objects []map[string]interface{}, inherited ...string) ([]Group, error) {
	var runtime, hub []map[string]interface{}
	for _, obj := range objects {
		class, err := Class(obj, inherited...)
		if err != nil {
			return nil, err
		}
		if class == oam.PlacementHub {
			hub = append(hub, obj)
			continue
		}
		runtime = append(runtime, obj)
	}
	var groups []Group
	if len(runtime) > 0 {
		groups = append(groups, Group{Name: base, Class: oam.PlacementRuntime, Objects: runtime})
	}
	if len(hub) > 0 {
		groups = append(groups, Group{Name: base + HubSuffix, Class: oam.PlacementHub, Objects: hub})
	}
	return groups, nil
}

// AllClusters is the placement of an installer who asked for none: an empty
// clusterLabelSelector, which matches every cluster, the hub included, and
// each cluster that joins later. On a single cluster it is the hub alone.
func AllClusters() *v1alpha1.Placement {
	return &v1alpha1.Placement{ClusterLabelSelector: map[string]string{}}
}

// Assemble builds the topology policies, one override policy per stage, and
// one deploy step per stage, in stage order. The hub topology selects the
// local cluster. The runtime topology is built from req, or from AllClusters
// when req is nil. A stage with no components is left out, and so is every
// mention of it in a later stage's After, so the caller lists every step a
// stage must follow, not only the nearest. A topology no stage uses is left
// out. req's namespace is not copied: placement here chooses clusters, not a
// namespace.
func Assemble(stages []Stage, req *v1alpha1.Placement, topologies Topologies) ([]map[string]interface{}, []map[string]interface{}) {
	emitted := map[string]bool{}
	usesHub, usesRuntime := false, false
	for _, st := range stages {
		if len(st.Components) == 0 {
			continue
		}
		emitted[st.Step] = true
		if st.Class == oam.PlacementHub {
			usesHub = true
		} else {
			usesRuntime = true
		}
	}

	var policies []map[string]interface{}
	if usesHub {
		hubPlace := v1alpha1.Placement{Clusters: []string{pkgmulticluster.Local}}
		policies = append(policies, policy(topologies.Hub, v1alpha1.TopologyPolicyType, TopologyProperties(hubPlace)))
	}
	if usesRuntime {
		if req == nil {
			req = AllClusters()
		}
		policies = append(policies, policy(topologies.Runtime, v1alpha1.TopologyPolicyType, TopologyProperties(*req)))
	}

	var steps []map[string]interface{}
	for _, st := range stages {
		if len(st.Components) == 0 {
			continue
		}
		policies = append(policies, policy(st.Override, v1alpha1.OverridePolicyType, map[string]interface{}{
			"selector": stringList(st.Components),
		}))
		topology := topologies.Runtime
		if st.Class == oam.PlacementHub {
			topology = topologies.Hub
		}
		var after []string
		for _, dep := range st.After {
			if emitted[dep] {
				after = append(after, dep)
			}
		}
		steps = append(steps, deployStep(st.Step, []string{topology, st.Override}, after))
	}
	return policies, steps
}

func policy(name, typ string, properties map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{
		"name":       name,
		"type":       typ,
		"properties": properties,
	}
}

func deployStep(name string, policies, after []string) map[string]interface{} {
	s := map[string]interface{}{
		"name": name,
		"type": "deploy",
		"properties": map[string]interface{}{
			"policies": stringList(policies),
		},
	}
	if len(after) > 0 {
		s["dependsOn"] = stringList(after)
	}
	return s
}

// TopologyProperties is p as topology policy properties. An empty
// clusterLabelSelector is kept: it matches every cluster.
func TopologyProperties(p v1alpha1.Placement) map[string]interface{} {
	props := map[string]interface{}{}
	if len(p.Clusters) > 0 {
		props["clusters"] = stringList(p.Clusters)
	}
	// A nil selector is absent. An empty selector is present, and the topology
	// policy treats a present selector as the cluster match, including an empty
	// one, which matches every cluster. Omitting the empty map would drop the
	// field and the policy would fall back to the local cluster.
	if p.ClusterLabelSelector != nil {
		sel := make(map[string]interface{}, len(p.ClusterLabelSelector))
		for k, v := range p.ClusterLabelSelector {
			sel[k] = v
		}
		props["clusterLabelSelector"] = sel
	}
	if p.AllowEmpty {
		props["allowEmpty"] = true
	}
	return props
}

func stringList(in []string) []interface{} {
	out := make([]interface{}, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func annotation(obj map[string]interface{}) (string, bool, error) {
	meta, _ := obj["metadata"].(map[string]interface{})
	if meta == nil {
		return "", false, nil
	}
	annos, _ := meta["annotations"].(map[string]interface{})
	if annos == nil {
		return "", false, nil
	}
	v, ok := annos[oam.AnnotationPlacement]
	if !ok || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("placement class on %s is not a string", objectName(obj))
	}
	return s, true, nil
}

// Normalize checks a placement value from a crate or line default.
// Hub and runtime are accepted. An empty value and any other value are errors.
func Normalize(v string) (string, error) {
	if err := oam.ValidatePlacement(v); err != nil {
		return "", err
	}
	return v, nil
}

func parseClass(v string, obj map[string]interface{}) (string, error) {
	if err := oam.ValidatePlacement(v); err != nil {
		return "", fmt.Errorf("placement on %s: %w", objectName(obj), err)
	}
	return v, nil
}

func objectName(obj map[string]interface{}) string {
	meta, _ := obj["metadata"].(map[string]interface{})
	if meta == nil {
		return "object"
	}
	name, _ := meta["name"].(string)
	if name == "" {
		return "object"
	}
	return name
}

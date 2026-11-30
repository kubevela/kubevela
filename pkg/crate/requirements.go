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

package crate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// ErrRequirementNotMet marks a crate or line whose system requirements the
// cluster does not meet, as opposed to a failure to find out.
var ErrRequirementNotMet = errors.New("crate system requirements not met")

// Requirements are what a crate or one of its lines needs of the cluster, the
// system block of _crate.cue or v<N>/_version.cue. They refuse an install;
// enabled is how a crate leaves a line out quietly.
type Requirements struct {
	// Vela is a semver constraint on vela-core.
	Vela string `json:"vela,omitempty"`
	// Kubernetes is a semver constraint on the cluster.
	Kubernetes string `json:"kubernetes,omitempty"`
	// FeatureGates are vela-core feature gates that must be on.
	FeatureGates []string `json:"featureGates,omitempty"`
	// APIs are kinds the cluster must serve.
	APIs []APIRef `json:"apis,omitempty"`
}

// APIRef names an API kind; Group is empty for the core API.
type APIRef struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

func (a APIRef) String() string {
	if a.Group == "" {
		return a.Kind
	}
	return a.Kind + "." + a.Group
}

// Facts are what requirements are checked against.
type Facts struct {
	VelaVersion       string
	KubernetesVersion string
	// Gate reports whether vela-core has the named gate and whether it is on.
	Gate func(name string) (on, known bool)
	// FeatureGates are vela-core's gates by name, on or off; nil when
	// unknown.
	FeatureGates map[string]bool
	// Serves reports whether the cluster serves the kind.
	Serves func(group, kind string) (bool, error)
}

func (r Requirements) empty() bool {
	return r.Vela == "" && r.Kubernetes == "" && len(r.FeatureGates) == 0 && len(r.APIs) == 0
}

// HasRequirements reports whether the crate or any of its lines declares one.
func (c *Crate) HasRequirements() bool {
	if !c.Requirements.empty() {
		return true
	}
	for _, l := range c.Lines {
		if !l.Requirements.empty() {
			return true
		}
	}
	return false
}

// readRequirements reads the system block of the control file at p.
func readRequirements(fsys fs.FS, p string) (Requirements, error) {
	val, exists, err := lookupCUEField(fsys, p, "system")
	if err != nil || !exists {
		return Requirements{}, err
	}
	raw, err := val.MarshalJSON()
	if err != nil {
		return Requirements{}, fmt.Errorf("%s: system: %w", p, err)
	}
	var r Requirements
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Requirements{}, fmt.Errorf("%s: system: %w", p, err)
	}
	for field, constraint := range map[string]string{"vela": r.Vela, "kubernetes": r.Kubernetes} {
		if constraint == "" {
			continue
		}
		if _, err := semver.NewConstraint(constraint); err != nil {
			return Requirements{}, fmt.Errorf("%s: system.%s %q is not a version constraint: %w", p, field, constraint, err)
		}
	}
	for i, g := range r.FeatureGates {
		if g == "" {
			return Requirements{}, fmt.Errorf("%s: system.featureGates[%d] is empty", p, i)
		}
	}
	for i, a := range r.APIs {
		if a.Kind == "" {
			return Requirements{}, fmt.Errorf("%s: system.apis[%d] must be {group, kind}; group is empty for the core API", p, i)
		}
	}
	return r, nil
}

// CheckRequirements checks a decided crate's requirements and those of each
// line it installs, naming every one the cluster does not meet.
func CheckRequirements(c *Crate, f Facts) error {
	if c.NeedsDecide() {
		return fmt.Errorf("crate %s has enabled conditions; decide it before checking its requirements", c.Name)
	}
	var unmet []string
	check := func(who string, r Requirements) error {
		for _, v := range []struct{ what, constraint, actual, where string }{
			{"KubeVela", r.Vela, f.VelaVersion, "vela-core is"},
			{"Kubernetes", r.Kubernetes, f.KubernetesVersion, "the cluster is"},
		} {
			if v.constraint != "" && !satisfies(v.actual, v.constraint) {
				unmet = append(unmet, fmt.Sprintf("%s needs %s %s; %s %s", who, v.what, v.constraint, v.where, v.actual))
			}
		}
		for _, g := range r.FeatureGates {
			switch on, known := f.Gate(g); {
			case !known:
				unmet = append(unmet, fmt.Sprintf("%s needs the feature gate %s, which vela-core does not have", who, g))
			case !on:
				unmet = append(unmet, fmt.Sprintf("%s needs the feature gate %s, which is off in vela-core; start it with --feature-gates=%s=true", who, g, g))
			}
		}
		for _, a := range r.APIs {
			served, err := f.Serves(a.Group, a.Kind)
			if err != nil {
				return fmt.Errorf("%s: check the API %s: %w", who, a, err)
			}
			if !served {
				unmet = append(unmet, fmt.Sprintf("%s needs the API %s, which the cluster does not serve", who, a))
			}
		}
		return nil
	}
	if c.Disabled {
		return nil
	}
	if err := check("crate "+c.Name, c.Requirements); err != nil {
		return err
	}
	for _, v := range sortedLineNames(c) {
		if line := c.Lines[v]; line.Enabled {
			if err := check(fmt.Sprintf("line %s of crate %s", v, c.Name), line.Requirements); err != nil {
				return err
			}
		}
	}
	if len(unmet) > 0 {
		return fmt.Errorf("%w: %s", ErrRequirementNotMet, strings.Join(unmet, "; "))
	}
	return nil
}

// satisfies checks actual against constraint the way an addon's system
// requirements are checked: a version that is not semver (a development
// build) is not checked, and a pre-release of a version does not meet a floor
// at that version.
func satisfies(actual, constraint string) bool {
	v, err := semver.NewVersion(strings.TrimPrefix(actual, "v"))
	if err != nil {
		return true
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return false
	}
	if c.Check(v) {
		return true
	}
	if v.Prerelease() == "" {
		return false
	}
	core, _ := v.SetPrerelease("")
	if strings.Contains(constraint, ">="+core.String()) {
		return false
	}
	return c.Check(&core)
}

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

package addon

import (
	"context"
	"fmt"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// featureGatesPath is where an addon declares the gates it needs.
const featureGatesPath = MetadataFileName + ": system.featureGates"

// checkFeatureGates refuses, with ErrVersionMismatch, unless every gate is on
// in the states vela-core publishes when it starts.
func checkFeatureGates(ctx context.Context, cli client.Client, gates []string) error {
	if len(gates) == 0 {
		return nil
	}
	cm, err := publishedGates(ctx, cli)
	if err != nil {
		return err
	}
	if cm == nil {
		return fmt.Errorf("%w: feature gates %s cannot be confirmed: vela-core publishes no ConfigMap %s/%s",
			ErrVersionMismatch, strings.Join(gates, ", "), oam.SystemDefinitionNamespace, features.FeatureGatesConfigMapName)
	}
	var problems []string
	for _, gate := range gates {
		switch state, ok := cm.Data[gate]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("vela-core has no feature gate %s", gate))
		case state != "true":
			problems = append(problems, fmt.Sprintf("feature gate %s is off in vela-core; start it with --feature-gates=%s=true", gate, gate))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrVersionMismatch, strings.Join(problems, "; "))
	}
	return nil
}

// lintFeatureGates checks the gates metadata.yaml and metadata.cue's
// system.conditional declare are KubeVela's, and that an addon importing
// crates declares EnableCrateComponent in metadata.yaml, which their type:
// crate components need. Inline crates and module imports, which render as
// inline crates do, need no gate.
func lintFeatureGates(pkg *InstallPackage) []LintFinding {
	known := map[string]bool{}
	for _, f := range features.KubeVelaFeatures() {
		known[string(f)] = true
	}
	declared := map[string]bool{}
	var out []LintFinding
	if pkg.SystemRequirements != nil {
		for _, gate := range pkg.SystemRequirements.FeatureGates {
			declared[gate] = true
			if !known[gate] {
				out = append(out, LintFinding{Severity: LintError, Path: featureGatesPath,
					Message: fmt.Sprintf("%s is not a KubeVela feature gate", gate)})
			}
		}
	}
	if pkg.Conditions != nil {
		for _, r := range pkg.Conditions.Requirements {
			for _, gate := range r.FeatureGates {
				if !known[gate] {
					out = append(out, LintFinding{Severity: LintError, Path: MetadataCUEFileName + ": " + r.Path + ".featureGates",
						Message: fmt.Sprintf("%s is not a KubeVela feature gate", gate)})
				}
			}
		}
	}
	crateImports := false
	for _, imp := range pkg.Imports {
		crateImports = crateImports || (imp.Enabled && imp.Lines == nil)
	}
	if crateImports && !declared[string(features.EnableCrateComponent)] {
		out = append(out, LintFinding{Severity: LintError, Path: featureGatesPath, Message: fmt.Sprintf(
			"the addon imports crates, which install as type: crate components; declare %s", features.EnableCrateComponent)})
	}
	return out
}

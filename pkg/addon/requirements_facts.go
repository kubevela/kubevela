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
	"fmt"
	"strings"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/version"
)

// CheckPlannedRequirements checks what enabling the addon requires against
// facts given rather than read from a cluster: metadata.yaml's feature gates,
// and each version, API and feature gate requirement the plan applies. A
// version that is not given, or is not a release, is not checked.
func CheckPlannedRequirements(addon *InstallPackage, plan *Plan, f crate.Facts) error {
	var unmet []string
	if sys := addon.SystemRequirements; sys != nil {
		for _, g := range sys.FeatureGates {
			if msg := gateUnmet(f, g); msg != "" {
				unmet = append(unmet, msg)
			}
		}
	}
	for _, r := range plan.Requirements {
		for _, g := range r.FeatureGates {
			if msg := gateUnmet(f, g); msg != "" {
				unmet = append(unmet, msg+" ("+r.From+")")
			}
		}
		if r.API != "" && !plan.APIs[r.API] {
			unmet = append(unmet, fmt.Sprintf("the API %s, which the cluster does not serve (%s)", r.API, r.From))
		}
		if msg, err := versionUnmet("KubeVela", r.Vela, f.VelaVersion, "vela-core is"); err != nil {
			return err
		} else if msg != "" {
			unmet = append(unmet, msg+" ("+r.From+")")
		}
		if msg, err := versionUnmet("Kubernetes", r.Kubernetes, f.KubernetesVersion, "the cluster is"); err != nil {
			return err
		} else if msg != "" {
			unmet = append(unmet, msg+" ("+r.From+")")
		}
	}
	if len(unmet) > 0 {
		return fmt.Errorf("%w: addon %s needs %s", ErrVersionMismatch, addon.Name, strings.Join(unmet, "; "))
	}
	return nil
}

// gateUnmet says why feature gate g is not met, or nothing when it is on.
func gateUnmet(f crate.Facts, g string) string {
	switch on, known := f.Gate(g); {
	case !known:
		return "vela-core has no feature gate " + g
	case !on:
		return "feature gate " + g + " is off in vela-core"
	}
	return ""
}

func versionUnmet(what, constraint, actual, is string) (string, error) {
	if constraint == "" || !version.IsOfficialKubeVelaVersion(actual) {
		return "", nil
	}
	ok, err := checkSemVer(actual, constraint)
	if err != nil || ok {
		return "", err
	}
	return fmt.Sprintf("%s %s; %s %s", what, constraint, is, actual), nil
}

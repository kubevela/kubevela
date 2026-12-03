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

	"github.com/Masterminds/semver/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// AnnotationAddonPreviousVersion records, on an addon's Application, the
// version its most recent version change came from.
const AnnotationAddonPreviousVersion = oam.AnnotationAddonPreviousVersion

// PreviousAddonVersion is the version the addon name's most recent version
// change came from, for a render of version target: the installed addon
// Application's version when it differs from target, else the one that
// Application records. It is empty on a fresh install.
func PreviousAddonVersion(ctx context.Context, cli client.Client, name, target string) (string, error) {
	app, err := FetchAddonRelatedApp(ctx, cli, name)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the installed addon %s: %w", name, err)
	}
	return previousVersionOf(app, target), nil
}

func previousVersionOf(installed *v1beta1.Application, target string) string {
	if v := installed.GetLabels()[oam.LabelAddonVersion]; v != "" && v != target {
		return v
	}
	return installed.GetAnnotations()[oam.AnnotationAddonPreviousVersion]
}

// installNamespace is the namespace the addon installs into.
func (pkg *InstallPackage) installNamespace() string {
	if pkg.Namespace != "" {
		return pkg.Namespace
	}
	return types.DefaultKubeVelaNS
}

// addonContext is the template's context.addon: namespace, the namespace
// the addon installs into, targetVersion, the version rendered,
// previousVersion, the one its most recent version change came from, and
// previousParameters and previousScenarios, those its most recent parameter
// change came from. The previous ones are absent on a fresh install.
func addonContext(pkg *InstallPackage) map[string]any {
	out := map[string]any{"targetVersion": versionContext(pkg.Version), "namespace": pkg.installNamespace()}
	if pkg.PreviousVersion != "" {
		out["previousVersion"] = versionContext(pkg.PreviousVersion)
	}
	if pkg.PreviousParameters != nil {
		out["previousParameters"] = pkg.PreviousParameters
	}
	if pkg.PreviousScenarios != nil {
		out["previousScenarios"] = pkg.PreviousScenarios
	}
	return out
}

// NewHubContext reads the hub through hub, the reader requirement checks
// use.
func NewHubContext(hub HubReader) (*HubContext, error) {
	cluster, facts, err := hub()
	if err != nil {
		return nil, err
	}
	return &HubContext{KubernetesVersion: cluster.KubernetesVersion.GitVersion, VelaVersion: cluster.VelaVersion, FeatureGates: facts.FeatureGates}, nil
}

// clusterContext is the template's context.cluster: kubernetesVersion and
// velaVersion, each absent when unknown.
func (h *HubContext) clusterContext() map[string]any {
	out := map[string]any{}
	if h == nil {
		return out
	}
	if h.KubernetesVersion != "" {
		out["kubernetesVersion"] = versionContext(h.KubernetesVersion)
	}
	if h.VelaVersion != "" {
		out["velaVersion"] = versionContext(h.VelaVersion)
	}
	return out
}

// versionContext is v as templates compare it: semver, v without a leading
// "v", and its major, minor and patch numbers. A version that is not
// semantic has semver as written and no numbers.
func versionContext(v string) map[string]any {
	parsed, ok := parseAddonVersion(v)
	if !ok {
		return map[string]any{"semver": v}
	}
	return map[string]any{
		"semver": strings.TrimPrefix(v, "v"),
		"major":  int64(parsed.Major()), //nolint:gosec // a version number fits in int64
		"minor":  int64(parsed.Minor()), //nolint:gosec // a version number fits in int64
		"patch":  int64(parsed.Patch()), //nolint:gosec // a version number fits in int64
	}
}

func parseAddonVersion(v string) (*semver.Version, bool) {
	parsed, err := semver.NewVersion(strings.TrimPrefix(v, "v"))
	return parsed, err == nil
}

// lintVersion warns when metadata.yaml's version is not semantic, since a
// template cannot compare context.addon versions against it.
func lintVersion(pkg *InstallPackage) []LintFinding {
	if pkg.Version == "" {
		return nil
	}
	if _, ok := parseAddonVersion(pkg.Version); ok {
		return nil
	}
	return []LintFinding{{Severity: LintWarning, Path: MetadataFileName + ": version",
		Message: fmt.Sprintf("%q is not a semantic version, so templates cannot compare context.addon versions against it", pkg.Version)}}
}

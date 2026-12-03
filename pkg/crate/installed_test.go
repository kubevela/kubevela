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
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func ownedApp(name string, labels, annotations map[string]string, policies ...v1beta1.AppPolicy) *v1beta1.Application {
	l := map[string]string{velatypes.LabelDefinitionCrate: name}
	for k, v := range labels {
		l[k] = v
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: OwnedApplicationName(name), Namespace: velatypes.DefaultKubeVelaNS, Labels: l, Annotations: annotations},
		Spec:       v1beta1.ApplicationSpec{Policies: policies},
	}
}

func crateDef(crate, apiVersion, name, namespace string, labels, annotations map[string]string) *v1beta1.ComponentDefinition {
	l := naming.IdentityLabels(crate, apiVersion, name)
	for k, v := range labels {
		l[k] = v
	}
	a := map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)}
	for k, v := range annotations {
		a[k] = v
	}
	return &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ComponentDefinitionKind},
		ObjectMeta: metav1.ObjectMeta{Name: naming.DefinitionName(crate, apiVersion, name), Namespace: namespace, Labels: l, Annotations: a},
		Spec:       v1beta1.ComponentDefinitionSpec{Crate: crate, APIVersion: apiVersion},
	}
}

// hub holds crate s3 1.2.0 from registry catalog, installed by addon aws and
// placed on clusters labelled env=prod: v1 kept deprecated, v2 installed from
// module kit-defs, v3 switched off, v4 recorded as installing with nothing
// yet. Crate rds was applied without an owned Application. Two definitions
// claim s3 that its Application did not apply in a line it records.
// appliedByCrate are labels with those the crate Application of crate puts
// on what it applies.
func appliedByCrate(crate string, labels map[string]string) map[string]string {
	out := map[string]string{oam.LabelAppName: OwnedApplicationName(crate), oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS}
	for k, v := range labels {
		out[k] = v
	}
	return out
}

func hub() client.Client {
	runtimePolicy := v1beta1.AppPolicy{Name: "crate-runtime", Type: v1alpha1.TopologyPolicyType,
		Properties: &runtime.RawExtension{Raw: []byte(`{"clusterLabelSelector":{"env":"prod"}}`)}}
	objs := []client.Object{
		ownedApp("s3", map[string]string{oam.LabelAppName: "addon-aws", oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS}, map[string]string{
			velatypes.AnnoCrateVersion:     "1.2.0",
			velatypes.AnnoCrateLines:       `{"v1":false,"v2":true,"v3":false,"v4":true}`,
			velatypes.AnnoCrateLineSources: `{"v2":{"name":"kit-defs","version":"2.3.0","registry":"catalog","revision":"2.3.0@sha256:bb"}}`,
			velatypes.AnnoCrateOrigin:      `{"name":"s3","version":"1.2.0","registry":"catalog","range":"~1.2.0","revision":"1.2.0@sha256:aa"}`,
		}, runtimePolicy),
		crateDef("s3", "v1", "bucket", velatypes.DefaultKubeVelaNS,
			appliedByCrate("s3", map[string]string{oam.LabelDefinitionDeprecated: "true"}), map[string]string{oam.AnnotationDefinitionDeprecatedBy: "aws@2.0.0"}),
		crateDef("s3", "v2", "policy", velatypes.DefaultKubeVelaNS, appliedByCrate("s3", nil), nil),
		crateDef("s3", "v2", "bucket", velatypes.DefaultKubeVelaNS, appliedByCrate("s3", nil), nil),
		// stamped s3 but applied by someone else, or in a line s3 never recorded
		crateDef("s3", "v2", "forged", "team-a", nil, nil),
		crateDef("s3", "v9", "stray", velatypes.DefaultKubeVelaNS, appliedByCrate("s3", nil), nil),
		crateDef("rds", "v1", "db", "team-a", map[string]string{oam.LabelDefinitionRetired: "true"}, nil),
	}
	return fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).Build()
}

func TestListInstalled(t *testing.T) {
	crates, err := ListInstalled(context.Background(), hub())
	require.NoError(t, err)
	require.Len(t, crates, 2)

	rds := crates[0]
	assert.Equal(t, "rds", rds.Name)
	assert.Empty(t, rds.Version)
	assert.Nil(t, rds.InstalledBy)
	assert.Nil(t, rds.Placement)
	require.Len(t, rds.Lines, 1)
	assert.Equal(t, LineRetired, rds.Lines[0].State)
	assert.Equal(t, []string{"v1"}, rds.ActiveLines())

	s3 := crates[1]
	assert.Equal(t, "s3", s3.Name)
	assert.Equal(t, "1.2.0", s3.Version)
	assert.Equal(t, "catalog", s3.Registry)
	assert.Equal(t, "~1.2.0", s3.Range)
	assert.Equal(t, "1.2.0@sha256:aa", s3.Revision)
	assert.Equal(t, &Installer{Application: "addon-aws", Namespace: velatypes.DefaultKubeVelaNS, Addon: "aws"}, s3.InstalledBy)
	assert.Equal(t, &v1alpha1.Placement{ClusterLabelSelector: map[string]string{"env": "prod"}}, s3.Placement)
	assert.Equal(t, 3, s3.DefinitionCount())
	assert.Equal(t, []string{"v1", "v2", "v4"}, s3.ActiveLines())

	states := map[string]LineState{}
	for _, l := range s3.Lines {
		states[l.APIVersion] = l.State
	}
	assert.Equal(t, map[string]LineState{"v1": LineDeprecated, "v2": LineInstalled, "v3": LineOff, "v4": LinePending}, states)

	v2 := s3.Lines[1]
	assert.Equal(t, &Source{Name: "kit-defs", Version: "2.3.0", Registry: "catalog", Revision: "2.3.0@sha256:bb"}, v2.Source)
	require.Len(t, v2.Definitions, 2)
	assert.Equal(t, "s3/v2/bucket", v2.Definitions[0].Name)
	assert.Equal(t, "s3/v2/policy", v2.Definitions[1].Name)

	v1 := s3.Lines[0].Definitions[0]
	assert.Equal(t, InstalledDefinition{
		Name: "s3/v1/bucket", ObjectName: naming.DefinitionName("s3", "v1", "bucket"), Kind: v1beta1.ComponentDefinitionKind,
		Namespace: velatypes.DefaultKubeVelaNS, Deprecated: true, DeprecatedBy: "aws@2.0.0",
	}, v1)
}

func TestInstalledCrateJSON(t *testing.T) {
	c, err := GetInstalled(context.Background(), hub(), "s3")
	require.NoError(t, err)
	raw, err := json.Marshal(c)
	require.NoError(t, err)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "s3", got["name"])
	assert.Equal(t, "1.2.0@sha256:aa", got["revision"])
	assert.Equal(t, map[string]interface{}{"application": "addon-aws", "namespace": "vela-system", "addon": "aws"}, got["installedBy"])
	assert.Equal(t, map[string]interface{}{"clusterLabelSelector": map[string]interface{}{"env": "prod"}}, got["placement"])
	lines := got["lines"].([]interface{})
	assert.Equal(t, "deprecated", lines[0].(map[string]interface{})["state"])
	assert.Equal(t, "v1", lines[0].(map[string]interface{})["apiVersion"])
}

func TestGetInstalledNotInstalled(t *testing.T) {
	_, err := GetInstalled(context.Background(), hub(), "dynamo")
	var notInstalled *NotInstalledError
	require.True(t, errors.As(err, &notInstalled))
	assert.Equal(t, "crate dynamo is not installed", err.Error())
}

func TestInstalledByAnApplication(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
		ownedApp("s3", map[string]string{oam.LabelAppName: "crate-s3-deploy", oam.LabelAppNamespace: "team-a"},
			map[string]string{velatypes.AnnoCrateLines: `{"v1":true}`}),
	).Build()
	c, err := GetInstalled(context.Background(), cli, "s3")
	require.NoError(t, err)
	assert.Equal(t, &Installer{Application: "crate-s3-deploy", Namespace: "team-a"}, c.InstalledBy)
	assert.Nil(t, c.Placement)
	assert.Equal(t, LinePending, c.Lines[0].State)
}

func TestSourceLineState(t *testing.T) {
	c := &Crate{}
	assert.Equal(t, LineOn, SourceLineState(c, Line{Enabled: true}))
	assert.Equal(t, LineOff, SourceLineState(c, Line{Enabled: false}))
	assert.Equal(t, LineConditional, SourceLineState(c, Line{Condition: &condition.File{}}))
	assert.Equal(t, LineOff, SourceLineState(&Crate{Disabled: true}, Line{Enabled: true}))
}

// An owned Application 1.12.0-alpha.3 wrote records its version under the
// older key, which is still read; the current key wins when both are set.
func TestRecordedVersionReadsTheAlpha3Key(t *testing.T) {
	assert.Equal(t, "1.0.0", RecordedVersion(map[string]string{velatypes.AnnoDefinitionCrateVersion: "1.0.0"}))
	assert.Equal(t, "1.1.0", RecordedVersion(map[string]string{velatypes.AnnoDefinitionCrateVersion: "1.0.0", velatypes.AnnoCrateVersion: "1.1.0"}))
	assert.Empty(t, RecordedVersion(nil))
}

func TestListInstalledReadsTheAlpha3VersionKey(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
		ownedApp("s3", nil, map[string]string{velatypes.AnnoDefinitionCrateVersion: "1.0.0"}),
	).Build()
	crates, err := ListInstalled(context.Background(), cli)
	require.NoError(t, err)
	require.Len(t, crates, 1)
	assert.Equal(t, "1.0.0", crates[0].Version)
}

// A crate Application written by 1.12.0-alpha.3 records no lines: its
// definitions count by who applied them alone.
func TestListInstalledCountsAnAlpha3CratesDefinitions(t *testing.T) {
	applied := map[string]string{oam.LabelAppName: OwnedApplicationName("s3"), oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
		ownedApp("s3", nil, map[string]string{velatypes.AnnoDefinitionCrateVersion: "1.0.0"}),
		crateDef("s3", "v1", "bucket", velatypes.DefaultKubeVelaNS, applied, nil),
		crateDef("s3", "v9", "planted", velatypes.DefaultKubeVelaNS, nil, nil),
	).Build()
	crates, err := ListInstalled(context.Background(), cli)
	require.NoError(t, err)
	require.Len(t, crates, 1)
	var names []string
	for _, l := range crates[0].Lines {
		for _, d := range l.Definitions {
			names = append(names, d.Name)
		}
	}
	assert.Equal(t, []string{"s3/v1/bucket"}, names, "a definition it did not apply is not counted")
}

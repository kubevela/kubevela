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

package accessrules

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

var (
	now         = time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	configMap   = schema.GroupKind{Kind: "ConfigMap"}
	deployment  = schema.GroupKind{Group: "apps", Kind: "Deployment"}
	clusterRole = schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}
	bucket      = schema.GroupKind{Group: "s3.aws.upbound.io", Kind: "Bucket"}
	pv          = schema.GroupKind{Kind: "PersistentVolume"}
)

func ns(name string, labels map[string]string) Namespace {
	return Namespace{Name: name, Labels: labels}
}

func part(t *testing.T, namespace, template, props string) *Part {
	t.Helper()
	p, err := Parse(namespace, "c", template, []byte(props))
	require.NoError(t, err)
	return p
}

func TestParseRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		namespace, template, props, want string
	}{
		"admin template outside vela-system": {"team-a", TemplateClusterScopedAccess, `{}`, "honoured only in namespace vela-system"},
		"unknown field": {"vela-system", TemplateNamespaceAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"readbleFrom":{}}]}`, "unknown field"},
		"bare star": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["*"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`, "matches every namespace"},
		"empty selector": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`, "set matchLabels, names or both"},
		"no name": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"namespaces":{"names":["a"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`, "name is required"},
		"name twice": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["Namespace.v1"]},{"name":"r","namespaces":{"names":["b"]},"read":["Namespace.v1"]}]}`, "used twice"},
		"bad kind": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"write":["ClusterRole"]}]}`, "Kind.version[.group]"},
		"broad group pattern": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"write":["*.io"]}]}`, "at least two parts"},
		"nothing granted": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]}}]}`, "set write, read, refObjects"},
		"bad expiry": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["Namespace.v1"],"expires":"March"}]}`, "neither a date"},
		"zero expiry time": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["Namespace.v1"],"expires":"0001-01-01T00:00:00Z"}]}`, "before the start of year 1"},
		"zero expiry date": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["Namespace.v1"],"expires":"0000-12-31"}]}`, "before the start of year 1"},
		"config rule without filter": {"vela-system", TemplateNamespaceAccess,
			`{"configs":{"rules":[{"name":"r","namespaces":{"names":["a"]},"readableFrom":{"names":["b"]}}]}}`, "set templates, configs or both"},
		"sharing bare star": {"team-a", TemplateNamespaceSharing,
			`{"readableBy":{"namespaces":{"names":["*"]}}}`, "matches every namespace"},
		"other template": {"vela-system", "image-registry", `{}`, "not an access-rule template"},
		"bad label key": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"matchLabels":{"bad key":"x"}},"read":["Namespace.v1"]}]}`, "is not a label key"},
		"bad namespace name": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["Team_A"]},"read":["Namespace.v1"]}]}`, "is not a namespace name"},
		"bad glob": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["team-["]},"read":["Namespace.v1"]}]}`, "not a valid glob"},
		"two kinds in one entry": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["Namespace.v1,Node.v1"]}]}`, "one kind per entry"},
		"sharing bad except": {"team-a", TemplateNamespaceSharing,
			`{"readableBy":{"namespaces":{"names":["team-b"]},"except":["ConfigMap"]}}`, "Kind.version[.group]"},
		"sharing config without filter": {"team-a", TemplateNamespaceSharing,
			`{"configs":[{"namespaces":{"names":["team-b"]}}]}`, "set templates, configs or both"},
		"sharing unknown field": {"team-a", TemplateNamespaceSharing,
			`{"readableBy":{"namespaces":{"names":["team-b"]}},"writeableBy":{}}`, "unknown field"},
		"bad within":        {"vela-system", TemplateNamespaceAccess, `{"sharing":{"within":{}}}`, "set matchLabels, names or both"},
		"bad config within": {"vela-system", TemplateNamespaceAccess, `{"configs":{"sharing":{"within":{"names":["*"]}}}}`, "matches every namespace"},
		"glob of wildcards only": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["?*"]},"read":["Namespace.v1"]}]}`, "matches every namespace"},
		"glob of a class only": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["[a-z]*"]},"read":["Namespace.v1"]}]}`, "matches every namespace"},
		"glob of a class with an escaped bracket": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["[a-z\\]]*"]},"read":["Namespace.v1"]}]}`, "matches every namespace"},
		"glob of a class starting with an escaped bracket": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["[\\]a-z]*"]},"read":["Namespace.v1"]}]}`, "matches every namespace"},
		"ResourceTracker read": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["ResourceTracker.v1beta1.core.oam.dev"]}]}`, "every Application's rendered objects"},
		"ClusterGateway read": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["ClusterGateway.v1alpha1.cluster.core.oam.dev"]}]}`, "a managed cluster's credentials"},
		"ResourceTracker refObjects": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"refObjects":["ResourceTracker.v1beta1.core.oam.dev"]}]}`, "every Application's rendered objects"},
		"fields differing only in case": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"],"Names":["b"]},"read":["Namespace.v1"]}]}`, "differ only in case"},
		"group pattern of a version": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["*.v1.apps"]}]}`, "names a group, not a version"},
		"group pattern over k8s.io": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"write":["*.k8s.io"]}]}`, "list their kinds one by one"},
		"group pattern over authorization.k8s.io": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"write":["*.authorization.k8s.io"]}]}`, "list their kinds one by one"},
		"group pattern over oam.dev": {"vela-system", TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"read":["*.oam.dev"]}]}`, "list their kinds one by one"},
		"peers without namespaces": {"vela-system", TemplateNamespaceAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["a"]},"readableFrom":{"except":["ConfigMap.v1"]}}]}`, "set matchLabels, names or both"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tc.namespace, "c", tc.template, []byte(tc.props))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestClusterScoped(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateClusterScopedAccess, `{"rules":[
		{"name":"crossplane","namespaces":{"matchLabels":{"crossplane":"true"},"names":["team-*"]},
		 "write":["ClusterRole.v1.rbac.authorization.k8s.io","*.aws.upbound.io"],"read":["Namespace.v1"],"report":true},
		{"name":"old","namespaces":{"names":["legacy"]},"write":["PersistentVolume.v1"],"expires":"2027-01-01"},
		{"name":"refs","namespaces":{"names":["refs"]},"refObjects":["PersistentVolume.v1"]}]}`))
	labelled := ns("team-a", map[string]string{"crossplane": "true"})

	src := s.ClusterScoped(now, renderscope.Write, labelled, clusterRole)
	require.NotNil(t, src)
	require.Equal(t, Source{Config: "vela-system/c", Rule: "crossplane", Report: true}, *src)
	require.NotNil(t, s.ClusterScoped(now, renderscope.Write, labelled, bucket), "group pattern")
	require.Nil(t, s.ClusterScoped(now, renderscope.Write, labelled, schema.GroupKind{Group: "aws.upbound.io", Kind: "ProviderConfig"}),
		"a group pattern covers the groups under it, not the group itself")
	require.NotNil(t, s.ClusterScoped(now, renderscope.Read, labelled, schema.GroupKind{Kind: "Namespace"}))
	require.Nil(t, s.ClusterScoped(now, renderscope.Read, labelled, clusterRole), "write does not grant read")
	require.Nil(t, s.ClusterScoped(now, renderscope.Write, ns("team-a", nil), clusterRole), "both the label and the name must match")
	require.Nil(t, s.ClusterScoped(now, renderscope.Write, ns("other", map[string]string{"crossplane": "true"}), clusterRole))
	require.Nil(t, s.ClusterScoped(now, renderscope.Write, ns("legacy", nil), pv), "expired")
	require.NotNil(t, s.ClusterScoped(now.AddDate(-1, 0, 0), renderscope.Write, ns("legacy", nil), pv), "not yet expired")
	require.Equal(t, []Source{{Config: "vela-system/c", Rule: "old"}}, s.Expired(now))
	require.NotNil(t, s.RefObjects(now, ns("refs", nil), pv))
	require.Nil(t, s.ClusterScoped(now, renderscope.Read, ns("refs", nil), pv), "refObjects does not grant reads")
	require.Nil(t, (*Set)(nil).ClusterScoped(now, renderscope.Write, labelled, clusterRole), "no rules")
}

func TestGlobsNeverMatchSystemNamespaces(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"glob","namespaces":{"names":["*-system","kube*"]},"readableFrom":{"namespaces":{"names":["team-a"]}}},
		{"name":"exact","namespaces":{"names":["kube-public"]},"readableFrom":{"namespaces":{"names":["team-a"]}}}]}`))
	a := ns("team-a", nil)
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, a, ns("vela-system", nil), configMap))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, a, ns("kube-system", nil), configMap))
	require.NotNil(t, s.CrossNamespace(now, renderscope.Read, a, ns("cert-system", nil), configMap))
	require.NotNil(t, s.CrossNamespace(now, renderscope.Read, a, ns("kube-public", nil), configMap), "an exact name matches")
}

// Label keys are case-sensitive, so two that differ only in case are two keys.
func TestMatchLabelsKeepCase(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateClusterScopedAccess,
		`{"rules":[{"name":"r","namespaces":{"matchLabels":{"Team":"a","team":"b"}},"read":["Namespace.v1"]}]}`))
	require.NotNil(t, s.ClusterScoped(now, renderscope.Read, ns("x", map[string]string{"Team": "a", "team": "b"}), schema.GroupKind{Kind: "Namespace"}))
}

func TestCrossNamespace(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"monitoring","namespaces":{"matchLabels":{"tenant":"true"}},
		 "readableFrom":{"namespaces":{"names":["monitoring"]},"except":["ConfigMap.v1"]}},
		{"name":"ops","namespaces":{"names":["shop-*"]},"writableFrom":{"namespaces":{"names":["platform-ops"]}}}]}`))
	tenant := ns("team-a", map[string]string{"tenant": "true"})
	require.NotNil(t, s.CrossNamespace(now, renderscope.Read, ns("monitoring", nil), tenant, deployment))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("monitoring", nil), tenant, configMap), "excepted")
	require.Nil(t, s.CrossNamespace(now, renderscope.Write, ns("monitoring", nil), tenant, deployment), "read does not grant write")
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("other", nil), tenant, deployment))
	require.NotNil(t, s.CrossNamespace(now, renderscope.Write, ns("platform-ops", nil), ns("shop-eu", nil), deployment))

	isolated := tenant
	isolated.Annotations = map[string]string{AnnotationIsolated: "true"}
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("monitoring", nil), isolated, deployment), "isolated")
}

func TestSharing(t *testing.T) {
	sharing := part(t, "team-a", TemplateNamespaceSharing, `{
		"readableBy":{"namespaces":{"names":["team-b","team-c"]},"except":["ConfigMap.v1"]},
		"writableBy":{"namespaces":{"names":["team-a-preview"]}},
		"configs":[{"namespaces":{"names":["team-b"]},"templates":["image-registry"]},
		           {"namespaces":{"names":["team-*"]},"configs":["shared-dns"]}]}`)
	a := ns("team-a", nil)
	b := ns("team-b", map[string]string{"tenant": "true"})
	c := ns("team-c", nil)

	s := NewSet(sharing)
	require.NotNil(t, s.CrossNamespace(now, renderscope.Read, b, a, deployment))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, b, a, configMap), "excepted")
	require.Nil(t, s.CrossNamespace(now, renderscope.Write, b, a, deployment))
	require.NotNil(t, s.CrossNamespace(now, renderscope.Write, ns("team-a-preview", nil), a, deployment))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, a, b, deployment), "sharing opens only its own namespace")

	require.NotNil(t, s.ConfigRead(now, b, a, "image-registry", "reg"))
	require.NotNil(t, s.ConfigRead(now, b, a, "image-registry", ""), "a list of the template's Configs")
	require.Nil(t, s.ConfigRead(now, c, a, "image-registry", "reg"))
	require.NotNil(t, s.ConfigRead(now, c, a, "dns", "shared-dns"))
	require.Nil(t, s.ConfigRead(now, c, a, "dns", "other"))

	t.Run("object grants never cover Configs", func(t *testing.T) {
		objectsOnly := NewSet(part(t, "team-a", TemplateNamespaceSharing, `{"readableBy":{"namespaces":{"names":["team-b"]}}}`))
		require.Nil(t, objectsOnly.ConfigRead(now, b, a, "image-registry", "reg"))
	})
	t.Run("turned off by an admin", func(t *testing.T) {
		off := NewSet(sharing, part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"enabled":false},"configs":{"sharing":{"enabled":false}}}`))
		require.Nil(t, off.CrossNamespace(now, renderscope.Read, b, a, deployment))
		require.Nil(t, off.ConfigRead(now, b, a, "image-registry", "reg"))
	})
	t.Run("capped by an admin", func(t *testing.T) {
		capped := NewSet(sharing, part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"within":{"matchLabels":{"tenant":"true"}}}}`))
		require.NotNil(t, capped.CrossNamespace(now, renderscope.Read, b, a, deployment))
		require.Nil(t, capped.CrossNamespace(now, renderscope.Read, c, a, deployment), "outside the cap")
		require.NotNil(t, capped.ConfigRead(now, c, a, "dns", "shared-dns"), "Configs have their own cap")
	})
	t.Run("the strictest cap applies", func(t *testing.T) {
		two := NewSet(sharing,
			part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"within":{"matchLabels":{"tenant":"true"}}}}`),
			part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"within":{"names":["team-c"]}}}`))
		require.Nil(t, two.CrossNamespace(now, renderscope.Read, b, a, deployment))
		require.Nil(t, two.CrossNamespace(now, renderscope.Read, c, a, deployment))
	})
	t.Run("isolated", func(t *testing.T) {
		locked := a
		locked.Annotations = map[string]string{AnnotationIsolated: "true"}
		require.Nil(t, s.CrossNamespace(now, renderscope.Read, b, locked, deployment))
		require.Nil(t, s.ConfigRead(now, b, locked, "image-registry", "reg"))
	})
}

func TestAdminConfigRules(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"configs":{"rules":[
		{"name":"registry","namespaces":{"matchLabels":{"tenant":"true"}},"readableFrom":{"names":["platform-config"]},"templates":["image-registry"]}]}}`))
	tenant := ns("team-a", map[string]string{"tenant": "true"})
	require.NotNil(t, s.ConfigRead(now, ns("platform-config", nil), tenant, "image-registry", "reg"))
	require.Nil(t, s.ConfigRead(now, ns("platform-config", nil), tenant, "dns", "reg"))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("platform-config", nil), tenant, configMap), "Config rules never cover objects")
}

func TestExpiry(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{
		"rules":[{"name":"objects","namespaces":{"names":["team-a"]},"readableFrom":{"namespaces":{"names":["team-b"]}},"expires":"2027-01-15"}],
		"configs":{"rules":[{"name":"configs","namespaces":{"names":["team-a"]},"readableFrom":{"names":["team-b"]},"templates":["dns"],"expires":"2027-01-15T12:00:00+01:00"}]}}`),
		part(t, "vela-system", TemplateClusterScopedAccess, `{"rules":[
		{"name":"refs","namespaces":{"names":["team-a"]},"refObjects":["PersistentVolume.v1"],"write":["PersistentVolume.v1"],"expires":"2027-01-15"}]}`))
	a, b := ns("team-a", nil), ns("team-b", nil)
	lastSecond := time.Date(2027, 1, 15, 23, 59, 59, 0, time.UTC)
	nextDay := time.Date(2027, 1, 16, 0, 0, 0, 0, time.UTC)

	require.NotNil(t, s.CrossNamespace(lastSecond, renderscope.Read, b, a, deployment), "a date runs to the end of that day in UTC")
	require.Nil(t, s.CrossNamespace(nextDay, renderscope.Read, b, a, deployment))
	require.NotNil(t, s.RefObjects(lastSecond, a, pv))
	require.Nil(t, s.RefObjects(nextDay, a, pv))

	require.NotNil(t, s.ConfigRead(time.Date(2027, 1, 15, 10, 59, 59, 0, time.UTC), b, a, "dns", "x"), "an RFC 3339 time keeps its offset")
	require.Nil(t, s.ConfigRead(time.Date(2027, 1, 15, 11, 0, 0, 0, time.UTC), b, a, "dns", "x"))

	require.Empty(t, s.Expired(time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)))
	require.ElementsMatch(t, []Source{
		{Config: "vela-system/c", Rule: "objects"},
		{Config: "vela-system/c", Rule: "configs"},
		{Config: "vela-system/c", Rule: "refs"},
	}, s.Expired(nextDay))
}

func TestClusterScopedGained(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateClusterScopedAccess, `{"rules":[
		{"name":"writes","namespaces":{"names":["team-*"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]},
		{"name":"reads","namespaces":{"names":["readers"]},"read":["StorageClass.v1.storage.k8s.io"]},
		{"name":"refs","namespaces":{"names":["referrers"]},"refObjects":["PersistentVolume.v1"]},
		{"name":"old","namespaces":{"names":["legacy"]},"write":["PersistentVolume.v1"],"expires":"2027-01-01"},
		{"name":"ops-roles","namespaces":{"names":["ops"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]},
		{"name":"ops-aws","namespaces":{"names":["ops"]},"write":["*.aws.upbound.io"]},
		{"name":"aws-s3","namespaces":{"names":["s3-team"]},"write":["*.s3.aws.upbound.io"]},
		{"name":"aws-all","namespaces":{"names":["aws-team"]},"write":["*.upbound.io"]}]}`))
	other := ns("other", nil)
	none := map[schema.GroupKind]struct{}{}

	src := s.ClusterScopedGained(now, other, ns("team-a", nil), none)
	require.NotNil(t, src)
	require.Equal(t, "writes", src.Rule)
	require.Nil(t, s.ClusterScopedGained(now, ns("team-b", nil), ns("team-a", nil), none), "the owner has the rule already")
	require.NotNil(t, s.ClusterScopedGained(now, other, ns("readers", nil), none), "reads are gained too")
	require.NotNil(t, s.ClusterScopedGained(now, other, ns("referrers", nil), none), "and refObjects")
	require.Nil(t, s.ClusterScopedGained(now, other, ns("legacy", nil), none), "expired")
	require.NotNil(t, s.ClusterScopedGained(now.AddDate(-1, 0, 0), other, ns("legacy", nil), none))

	t.Run("an owner holding the same kinds by another rule gains nothing", func(t *testing.T) {
		require.Nil(t, s.ClusterScopedGained(now, ns("ops", nil), ns("team-a", nil), none))
		require.NotNil(t, s.ClusterScopedGained(now, ns("team-a", nil), ns("ops", nil), none), "team-a has no aws rule")
		require.Nil(t, s.ClusterScopedGained(now, ns("ops", nil), ns("s3-team", nil), none), "a narrower group pattern")
		require.NotNil(t, s.ClusterScopedGained(now, ns("ops", nil), ns("aws-team", nil), none), "a broader group pattern")
		require.NotNil(t, s.ClusterScopedGained(now, ns("readers", nil), ns("team-a", nil), none), "a read does not hold a write")
	})
	t.Run("or by its Namespace annotation", func(t *testing.T) {
		roles := map[schema.GroupKind]struct{}{renderscope.GroupKindKey("rbac.authorization.k8s.io", "ClusterRole"): {}}
		require.Nil(t, s.ClusterScopedGained(now, other, ns("team-a", nil), roles))
		require.NotNil(t, s.ClusterScopedGained(now, other, ns("s3-team", nil), roles), "an annotation lists kinds, never a group pattern")
	})

	require.Nil(t, (*Set)(nil).ClusterScopedGained(now, other, ns("team-a", nil), none))
	require.Nil(t, (*Set)(nil).RefObjects(now, ns("readers", nil), pv))
	require.Nil(t, (*Set)(nil).CrossNamespace(now, renderscope.Read, other, ns("team-a", nil), deployment))
	require.Nil(t, (*Set)(nil).ConfigRead(now, other, ns("team-a", nil), "dns", ""))
	require.Nil(t, (*Set)(nil).Expired(now))
}

func TestLabelsNeverMatchSystemNamespaces(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"prod","namespaces":{"matchLabels":{"env":"prod"}},"writableFrom":{"namespaces":{"matchLabels":{"env":"prod"}}}}],
		"configs":{"rules":[{"name":"c","namespaces":{"matchLabels":{"env":"prod"}},"readableFrom":{"matchLabels":{"env":"prod"}},"templates":["dns"]}]}}`),
		part(t, "vela-system", TemplateClusterScopedAccess, `{"rules":[
		{"name":"cs","namespaces":{"matchLabels":{"env":"prod"}},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`))
	prod := map[string]string{"env": "prod"}
	a := ns("team-a", prod)
	for _, system := range []string{"vela-system", "kube-system", "kube-public"} {
		sys := ns(system, prod)
		require.Nil(t, s.CrossNamespace(now, renderscope.Write, a, sys, deployment), "into %s", system)
		require.Nil(t, s.CrossNamespace(now, renderscope.Write, sys, a, deployment), "from %s", system)
		require.Nil(t, s.ConfigRead(now, a, sys, "dns", "x"), "Configs in %s", system)
		require.Nil(t, s.ClusterScoped(now, renderscope.Write, sys, clusterRole), "cluster-scoped for %s", system)
	}
	require.NotNil(t, s.CrossNamespace(now, renderscope.Write, a, ns("team-b", prod), deployment))

	named := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"r","namespaces":{"matchLabels":{"env":"prod"},"names":["kube-public"]},"readableFrom":{"namespaces":{"names":["team-a"]}}}]}`))
	require.NotNil(t, named.CrossNamespace(now, renderscope.Read, a, ns("kube-public", prod), deployment), "named exactly, with the label")
}

func TestCrossNamespacePeers(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"ops","namespaces":{"names":["shop-*"]},
		 "writableFrom":{"namespaces":{"names":["platform-ops"]},"except":["Deployment.v1.apps"]}},
		{"name":"system-glob","namespaces":{"names":["shop-*"]},
		 "readableFrom":{"namespaces":{"names":["kube-*","*-system"]}}}]}`))
	shop := ns("shop-eu", nil)
	require.Nil(t, s.CrossNamespace(now, renderscope.Write, ns("platform-ops", nil), shop, deployment), "writableFrom except")
	require.NotNil(t, s.CrossNamespace(now, renderscope.Write, ns("platform-ops", nil), shop, configMap))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("kube-system", nil), shop, deployment), "a consumer glob never matches kube-*")
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, ns("vela-system", nil), shop, deployment), "nor vela-system")
	require.NotNil(t, s.CrossNamespace(now, renderscope.Read, ns("cert-system", nil), shop, deployment))
	require.Nil(t, s.CrossNamespace(now, renderscope.Read, shop, shop, deployment), "a namespace never needs a rule for itself")
}

func TestStrictestLimit(t *testing.T) {
	sharing := part(t, "team-a", TemplateNamespaceSharing, `{"readableBy":{"namespaces":{"names":["team-b"]}},
		"configs":[{"namespaces":{"names":["team-b","team-c"]},"templates":["dns"]}]}`)
	a, b, c := ns("team-a", nil), ns("team-b", map[string]string{"tenant": "true"}), ns("team-c", nil)

	t.Run("off in one Config, on in another", func(t *testing.T) {
		s := NewSet(sharing,
			part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"enabled":true}}`),
			part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"enabled":false}}`))
		require.Nil(t, s.CrossNamespace(now, renderscope.Read, b, a, deployment))
		require.NotNil(t, s.ConfigRead(now, b, a, "dns", "x"), "Config sharing has its own switch")
	})
	t.Run("Config sharing within every cap", func(t *testing.T) {
		s := NewSet(sharing,
			part(t, "vela-system", TemplateNamespaceAccess, `{"configs":{"sharing":{"within":{"names":["team-b","team-c"]}}}}`),
			part(t, "vela-system", TemplateNamespaceAccess, `{"configs":{"sharing":{"within":{"matchLabels":{"tenant":"true"}}}}}`))
		require.NotNil(t, s.ConfigRead(now, b, a, "dns", "x"))
		require.Nil(t, s.ConfigRead(now, c, a, "dns", "x"), "outside the second cap")
	})
	t.Run("caps never limit an admin rule", func(t *testing.T) {
		s := NewSet(sharing, part(t, "vela-system", TemplateNamespaceAccess, `{"sharing":{"enabled":false},
			"rules":[{"name":"r","namespaces":{"names":["team-a"]},"readableFrom":{"namespaces":{"names":["team-c"]}}}]}`))
		require.NotNil(t, s.CrossNamespace(now, renderscope.Read, c, a, deployment))
	})
}

func TestGlobHasLiteral(t *testing.T) {
	for glob, want := range map[string]bool{
		"team-*": true, "*-prod": true, `\*`: true, "[ab]x": true, "x[ab]": true,
		"*": false, "?*": false, "[a-z]*": false, `[a-z\]]*`: false, `[\]a-z]*`: false, `[^a]*`: false, `[\\]*`: false,
	} {
		require.Equal(t, want, globHasLiteral(glob), glob)
	}
}

// An except list only narrows a grant, so it may name the protected groups.
func TestExceptNamesAnyGroup(t *testing.T) {
	s := NewSet(part(t, "vela-system", TemplateNamespaceAccess, `{"rules":[
		{"name":"ops","namespaces":{"names":["shop-*"]},"writableFrom":{"namespaces":{"names":["platform-ops"]},"except":["*.k8s.io"]}}]}`))
	require.NotNil(t, s.CrossNamespace(now, renderscope.Write, ns("platform-ops", nil), ns("shop-eu", nil), deployment))
	require.Nil(t, s.CrossNamespace(now, renderscope.Write, ns("platform-ops", nil), ns("shop-eu", nil), schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}), "excepted")
}

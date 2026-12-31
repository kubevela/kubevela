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

package reader

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// cluster is what the tests read: legacy configs as the CLI wrote them, and
// Configs as the controller leaves them.
type cluster struct {
	client.Client
	t *testing.T
	// asked are the reviews made, as "user verb resource namespace/name";
	// allow answers them.
	asked []string
	allow string
}

func newCluster(t *testing.T, objs ...client.Object) *cluster {
	t.Helper()
	c := &cluster{t: t}
	c.Client = fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, w client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			sar, ok := obj.(*authorizationv1.SubjectAccessReview)
			if !ok {
				return w.Create(ctx, obj, opts...)
			}
			a := sar.Spec.ResourceAttributes
			q := sar.Spec.User + " " + a.Verb + " " + a.Resource + " " + a.Namespace + "/" + a.Name
			c.asked = append(c.asked, q)
			sar.Status.Allowed = q == c.allow
			return nil
		},
	}).Build()
	snap := registry.Snapshot()
	registry.RegisterAs[configread.Reader](Reader{Client: c})
	t.Cleanup(func() { registry.Restore(snap) })
	return c
}

func (c *cluster) legacyTemplate(ns, cueTemplate string) {
	c.t.Helper()
	f := config.NewConfigFactory(c)
	tmpl, err := f.ParseTemplate(context.Background(), "", []byte(cueTemplate))
	require.NoError(c.t, err)
	require.NoError(c.t, f.CreateOrUpdateConfigTemplate(context.Background(), ns, tmpl))
}

func (c *cluster) legacyConfig(ns, name, tmplNS, tmpl string, props map[string]any) {
	c.t.Helper()
	f := config.NewConfigFactory(c)
	cfg, err := f.ParseConfig(context.Background(), config.NamespacedName{Name: tmpl, Namespace: tmplNS},
		config.Metadata{NamespacedName: config.NamespacedName{Name: name, Namespace: ns}, Alias: "The " + name, Properties: props})
	require.NoError(c.t, err)
	require.NoError(c.t, f.CreateOrUpdateConfig(context.Background(), cfg, ns))
}

const endpoint = `
metadata: {name: "endpoint", alias: "Endpoint", description: "Where a service is"}
template: parameter: url: string
`

const database = `
metadata: name: "database"
template: {
	outputs: settings: {
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: {name: context.name + "-settings", namespace: context.namespace}
	}
	parameter: host: string
}
`

const token = `
metadata: {name: "token", sensitive: true}
template: parameter: token: string
`

func cr(ns, name, tmplNS, tmpl string, change ...func(*configv1alpha1.Config)) *configv1alpha1.Config {
	c := &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 2},
		Spec: configv1alpha1.ConfigSpec{TemplateRef: &configv1alpha1.ConfigTemplateReference{Namespace: tmplNS, Name: tmpl},
			Alias: "From " + name, Properties: &runtime.RawExtension{Raw: []byte(`{"url":"new"}`)}},
		Status: configv1alpha1.ConfigStatus{Phase: configv1alpha1.ConfigPhaseAvailable, ObservedGeneration: 2},
	}
	for _, f := range change {
		f(c)
	}
	return c
}

func crTemplate(ns, name string, change ...func(*configv1alpha1.ConfigTemplate)) *configv1alpha1.ConfigTemplate {
	c := &configv1alpha1.ConfigTemplate{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       configv1alpha1.ConfigTemplateSpec{Template: "template: parameter: url: string", Scope: "namespace", Alias: "T", Description: "D"},
		Status: configv1alpha1.ConfigTemplateStatus{Phase: configv1alpha1.ConfigTemplatePhaseAvailable,
			Schema: &runtime.RawExtension{Raw: []byte(`{"type":"object","required":["url"],"properties":{"url":{"type":"string"}}}`)}},
	}
	for _, f := range change {
		f(c)
	}
	return c
}

func system(c *configv1alpha1.ConfigTemplate) { c.Spec.Scope = "system" }

func in(ns string) context.Context { return renderscope.WithAppNamespace(context.Background(), ns) }

func as(ns, name string) context.Context {
	return velaconfig.WithConsumerUser(in(ns), &user.DefaultInfo{Name: name})
}

func eval(ctx context.Context, src string) (cue.Value, error) {
	v, err := cuex.NewCompilerWithInternalPackages(configread.Package).CompileString(ctx, "import \"vela/config\"\nr: config."+src)
	if err != nil {
		return v, err
	}
	return v.LookupPath(cue.ParsePath("r.$returns")), v.Validate(cue.Concrete(true))
}

func has(t *testing.T, v cue.Value, want string) {
	t.Helper()
	b, err := v.MarshalJSON()
	require.NoError(t, err)
	require.JSONEq(t, want, string(b))
}

func TestGetALegacyConfig(t *testing.T) {
	c := newCluster(t)
	c.legacyTemplate("vela-system", database)
	c.legacyConfig("team-a", "db", "vela-system", "database", map[string]any{"host": "db.local"})
	v, err := eval(in("team-a"), `#Get & {$params: name: "db"}`)
	require.NoError(t, err)
	has(t, v, `{"found":true,"name":"db","namespace":"team-a","alias":"The db","description":"","phase":"Available","message":"",
		"template":{"name":"database","namespace":"vela-system"},"properties":{"host":"db.local"},
		"output":{"apiVersion":"v1","kind":"Secret","name":"db","namespace":"team-a"},
		"outputs":{"settings":{"apiVersion":"v1","kind":"ConfigMap","name":"db-settings","namespace":"team-a"}}}`)
}

func TestGetWhatIsNotAConfig(t *testing.T) {
	newCluster(t,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "plain"}, Data: map[string][]byte{"password": []byte("x")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "cached", Labels: map[string]string{
			types.LabelConfigCatalog: types.VelaCoreConfig, types.LabelSourceDefinitionName: "s"}}, Data: map[string][]byte{"input-properties": []byte("a: b")}})
	for _, name := range []string{"nope", "plain", "cached"} {
		v, err := eval(in("team-a"), `#Get & {$params: name: "`+name+`"}`)
		require.NoError(t, err, name)
		has(t, v, `{"found":false,"name":"`+name+`","namespace":"team-a","alias":"","description":"","phase":"","message":"",
			"template":{"name":""},"properties":{},"outputs":{}}`)
	}
}

// The Secret of a Config still holds what the last render gave it.
func TestGetGivesNoPropertiesUntilTheSpecIsRendered(t *testing.T) {
	failed := func(c *configv1alpha1.Config) {
		c.Status.Phase = configv1alpha1.ConfigPhaseError
		c.Status.SetConditions(condition.Condition{Type: condition.TypeSynced, Status: "False", Message: "url is wrong"})
	}
	cases := map[string]struct {
		change         func(*configv1alpha1.Config)
		phase, message string
	}{
		"rendered":   {func(*configv1alpha1.Config) {}, "Available", ""},
		"no status":  {func(c *configv1alpha1.Config) { c.Status = configv1alpha1.ConfigStatus{} }, "Pending", ""},
		"edited":     {func(c *configv1alpha1.Config) { c.Generation = 3 }, "Pending", ""},
		"failed":     {failed, "Error", "url is wrong"},
		"old failed": {func(c *configv1alpha1.Config) { failed(c); c.Generation = 3 }, "Pending", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, cr("team-a", "api", "vela-system", "endpoint", tc.change))
			c.legacyTemplate("vela-system", endpoint)
			c.legacyConfig("team-a", "api", "vela-system", "endpoint", map[string]any{"url": "old"})
			v, err := eval(in("team-a"), `#Get & {$params: name: "api"}`)
			require.NoError(t, err)
			l, err := eval(in("team-a"), `#List & {$params: {}}`)
			require.NoError(t, err)
			for path, v := range map[string]cue.Value{"get": v, "list": l.LookupPath(cue.ParsePath("configs[0]"))} {
				phase, _ := v.LookupPath(cue.ParsePath("phase")).String()
				require.Equal(t, tc.phase, phase, path)
				alias, _ := v.LookupPath(cue.ParsePath("alias")).String()
				require.Equal(t, "From api", alias, path)
				require.Equal(t, tc.phase == "Available", v.LookupPath(cue.ParsePath("properties.url")).Exists(), path)
			}
			message, _ := v.LookupPath(cue.ParsePath("message")).String()
			require.Equal(t, tc.message, message)
			require.Equal(t, tc.phase == "Available", v.LookupPath(cue.ParsePath("output")).Exists())
		})
	}
}

func TestAConfigWhoseSecretHasGoneIsPending(t *testing.T) {
	newCluster(t, cr("team-a", "api", "vela-system", "endpoint"))
	v, err := eval(in("team-a"), `#Get & {$params: name: "api"}`)
	require.NoError(t, err)
	phase, _ := v.LookupPath(cue.ParsePath("phase")).String()
	require.Equal(t, "Pending", phase)
	v, err = eval(in("team-a"), `#List & {$params: {}}`)
	require.NoError(t, err)
	phase, _ = v.LookupPath(cue.ParsePath("configs[0].phase")).String()
	require.Equal(t, "Pending", phase)
}

func TestSensitiveConfigs(t *testing.T) {
	pending := func(c *configv1alpha1.Config) { c.Status = configv1alpha1.ConfigStatus{} }
	c := newCluster(t,
		cr("team-a", "by-template", "vela-system", "token", pending),
		cr("team-a", "by-source", "vela-system", "endpoint", pending, func(c *configv1alpha1.Config) {
			c.Spec.Properties, c.Spec.PropertiesFrom = nil, &configv1alpha1.PropertiesReference{}
		}),
		cr("team-a", "open", "vela-system", "endpoint", pending))
	c.legacyTemplate("vela-system", token)
	c.legacyTemplate("vela-system", endpoint)
	c.legacyConfig("team-a", "legacy", "vela-system", "token", map[string]any{"token": "s3cr3t"})
	for _, name := range []string{"by-template", "by-source", "legacy"} {
		_, err := eval(in("team-a"), `#Get & {$params: name: "`+name+`"}`)
		require.ErrorContains(t, err, config.ErrSensitiveConfig.Error(), name)
	}
	v, err := eval(in("team-a"), `#List & {$params: {}}`)
	require.NoError(t, err)
	b, err := v.MarshalJSON()
	require.NoError(t, err)
	require.NotContains(t, string(b), "s3cr3t")
	got := map[string]bool{}
	it, err := v.LookupPath(cue.ParsePath("configs")).List()
	require.NoError(t, err)
	for it.Next() {
		name, _ := it.Value().LookupPath(cue.ParsePath("name")).String()
		got[name], _ = it.Value().LookupPath(cue.ParsePath("sensitive")).Bool()
	}
	require.Equal(t, map[string]bool{"by-template": true, "by-source": true, "legacy": true, "open": false}, got)
}

func names(t *testing.T, v cue.Value, field string) []string {
	t.Helper()
	out := []string{}
	it, err := v.LookupPath(cue.ParsePath(field)).List()
	require.NoError(t, err)
	for it.Next() {
		name, _ := it.Value().LookupPath(cue.ParsePath("name")).String()
		out = append(out, name)
	}
	return out
}

func TestListByTemplateLeavesOutWhatSourcesKeep(t *testing.T) {
	c := newCluster(t, crTemplate("team-a", "endpoint"),
		cr("team-a", "c-team", "team-a", "endpoint"),
		cr("team-a", "b-shared", "", "endpoint"),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "cached", Labels: map[string]string{
			types.LabelConfigCatalog: types.VelaCoreConfig, types.LabelConfigType: "endpoint", types.LabelSourceDefinitionName: "s"}}})
	c.legacyTemplate("vela-system", endpoint)
	c.legacyTemplate("vela-system", database)
	c.legacyConfig("team-a", "a-legacy", "vela-system", "endpoint", map[string]any{"url": "u"})
	c.legacyConfig("team-a", "db", "vela-system", "database", map[string]any{"host": "h"})
	for params, want := range map[string][]string{
		`{}`:                               {"a-legacy", "b-shared", "c-team", "db"},
		`template: "endpoint"`:             {"a-legacy", "b-shared"},
		`template: "vela-system/endpoint"`: {"a-legacy", "b-shared"},
		`template: "team-a/endpoint"`:      {"c-team"},
		`template: "nope"`:                 {},
	} {
		v, err := eval(in("team-a"), `#List & {$params: `+params+`}`)
		require.NoError(t, err, params)
		require.Equal(t, want, names(t, v, "configs"), params)
	}
}

func TestConfigsOfAnotherNamespace(t *testing.T) {
	c := newCluster(t, crTemplate("team-b", "endpoint"), cr("vela-system", "private", "team-b", "endpoint"))
	c.legacyTemplate("vela-system", endpoint)
	c.legacyConfig("team-b", "api", "vela-system", "endpoint", map[string]any{"url": "u"})
	c.legacyConfig("vela-system", "shared", "vela-system", "endpoint", map[string]any{"url": "u"})

	for _, src := range []string{
		`#Get & {$params: {name: "api", namespace: "team-b"}}`,
		`#Get & {$params: {name: "nope", namespace: "team-b"}}`,
		`#List & {$params: {namespace: "team-b"}}`,
		`#List & {$params: {namespace: "vela-system"}}`,
		`#List & {$params: {namespace: "vela-system", template: "team-b/endpoint"}}`,
		`#Get & {$params: {name: "private", namespace: "vela-system"}}`,
	} {
		_, err := eval(in("team-a"), src)
		require.ErrorContains(t, err, "outside the application's namespace team-a", src)
	}
	_, err := eval(in("team-a"), `#Get & {$params: {name: "shared", namespace: "vela-system"}}`)
	require.NoError(t, err, "made from a system template")
	v, err := eval(in("team-a"), `#List & {$params: {namespace: "vela-system", template: "endpoint"}}`)
	require.NoError(t, err)
	require.Equal(t, []string{"shared"}, names(t, v, "configs"))

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.AuthenticateApplication, true)
	// This cluster serves no Config kind, so its configs are Secrets.
	c.allow = "alice get secrets team-b/api"
	_, err = eval(as("team-a", "alice"), `#Get & {$params: {name: "api", namespace: "team-b"}}`)
	require.NoError(t, err)
	_, err = eval(as("team-a", "bob"), `#Get & {$params: {name: "api", namespace: "team-b"}}`)
	require.ErrorContains(t, err, "bob may not")
}

func TestTemplate(t *testing.T) {
	c := newCluster(t, crTemplate("vela-system", "crd", system), crTemplate("team-a", "own"),
		crTemplate("team-a", "broken", func(ct *configv1alpha1.ConfigTemplate) {
			ct.Status.Phase = configv1alpha1.ConfigTemplatePhaseError
			ct.Status.SetConditions(condition.Condition{Type: condition.TypeSynced, Status: "False", Message: "bad CUE"})
		}),
		crTemplate("team-a", "new", func(ct *configv1alpha1.ConfigTemplate) { ct.Status = configv1alpha1.ConfigTemplateStatus{} }))
	c.legacyTemplate("vela-system", endpoint)
	schema := `{"type":"object","required":["url"],"properties":{"url":{"type":"string"}}}`

	v, err := eval(in("team-a"), `#Template & {$params: name: "crd"}`)
	require.NoError(t, err)
	has(t, v, `{"found":true,"name":"crd","namespace":"vela-system","alias":"T","description":"D","scope":"system","sensitive":false,"phase":"Available","message":"","schema":`+schema+`}`)
	v, err = eval(in("team-a"), `#Template & {$params: {name: "own", namespace: "team-a"}}`)
	require.NoError(t, err)
	has(t, v, `{"found":true,"name":"own","namespace":"team-a","alias":"T","description":"D","scope":"namespace","sensitive":false,"phase":"Available","message":"","schema":`+schema+`}`)
	v, err = eval(in("team-a"), `#Template & {$params: {name: "broken", namespace: "team-a"}}`)
	require.NoError(t, err)
	has(t, v, `{"found":true,"name":"broken","namespace":"team-a","alias":"T","description":"D","scope":"namespace","sensitive":false,"phase":"Error","message":"bad CUE"}`)
	v, err = eval(in("team-a"), `#Template & {$params: {name: "new", namespace: "team-a"}}`)
	require.NoError(t, err)
	has(t, v, `{"found":true,"name":"new","namespace":"team-a","alias":"T","description":"D","scope":"namespace","sensitive":false,"phase":"Pending","message":""}`)

	v, err = eval(in("team-a"), `#Template & {$params: name: "endpoint"}`)
	require.NoError(t, err)
	for path, want := range map[string]string{"alias": "Endpoint", "description": "Where a service is", "scope": "system", "phase": "Available", "schema.properties.url.type": "string"} {
		got, err := v.LookupPath(cue.ParsePath(path)).String()
		require.NoError(t, err, path)
		require.Equal(t, want, got, path)
	}
	v, err = eval(in("team-a"), `#Template & {$params: name: "nope"}`)
	require.NoError(t, err)
	has(t, v, `{"found":false,"name":"nope","namespace":"vela-system","alias":"","description":"","scope":"","sensitive":false,"phase":"","message":""}`)
}

func TestTemplatesOfAnotherNamespace(t *testing.T) {
	c := newCluster(t, crTemplate("vela-system", "shared", system), crTemplate("vela-system", "internal"),
		crTemplate("team-b", "theirs"), crTemplate("team-b", "claims-system", system), crTemplate("team-a", "own"),
		crTemplate("vela-system", "generated", system, func(ct *configv1alpha1.ConfigTemplate) {
			ct.Labels = map[string]string{types.LabelSourceDefinitionName: "s"}
		}))
	c.legacyTemplate("vela-system", endpoint)

	for _, src := range []string{
		`#Template & {$params: {name: "internal"}}`,
		`#Template & {$params: {name: "theirs", namespace: "team-b"}}`,
		`#Template & {$params: {name: "claims-system", namespace: "team-b"}}`,
		`#Template & {$params: {name: "nope", namespace: "team-b"}}`,
	} {
		_, err := eval(in("team-a"), src)
		require.ErrorContains(t, err, "is namespace-scoped", src)
	}
	_, err := eval(in("team-a"), `#Templates & {$params: namespace: "team-b"}`)
	require.ErrorContains(t, err, "outside the application's")
	v, err := eval(in("team-a"), `#Templates & {$params: {}}`)
	require.NoError(t, err)
	require.Equal(t, []string{"endpoint", "shared"}, names(t, v, "templates"))
	v, err = eval(in("team-a"), `#Templates & {$params: namespace: "team-a"}`)
	require.NoError(t, err)
	require.Equal(t, []string{"own"}, names(t, v, "templates"))
	v, err = eval(in("vela-system"), `#Templates & {$params: {}}`)
	require.NoError(t, err)
	require.Equal(t, []string{"endpoint", "internal", "shared"}, names(t, v, "templates"))

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.AuthenticateApplication, true)
	c.allow = "alice list configtemplates team-b/"
	v, err = eval(as("team-a", "alice"), `#Templates & {$params: namespace: "team-b"}`)
	require.NoError(t, err)
	require.Equal(t, []string{"claims-system", "theirs"}, names(t, v, "templates"))
	c.allow = "alice get configtemplates team-b/theirs"
	_, err = eval(as("team-a", "alice"), `#Template & {$params: {name: "theirs", namespace: "team-b"}}`)
	require.NoError(t, err)
	_, err = eval(as("team-a", "bob"), `#Template & {$params: {name: "theirs", namespace: "team-b"}}`)
	require.ErrorContains(t, err, "bob may not")
}

func TestAListTooLongIsRefused(t *testing.T) {
	was := configread.MaxListItems
	configread.MaxListItems = 1
	t.Cleanup(func() { configread.MaxListItems = was })
	newCluster(t, crTemplate("team-a", "one"), crTemplate("team-a", "two"), cr("team-a", "one", "", "x"), cr("team-a", "two", "", "x"))
	_, err := eval(in("team-a"), `#List & {$params: {}}`)
	require.ErrorContains(t, err, "more than 1")
	_, err = eval(in("team-a"), `#Templates & {$params: namespace: "team-a"}`)
	require.ErrorContains(t, err, "more than 1")
}

func TestOutsideAnApplication(t *testing.T) {
	newCluster(t)
	_, err := eval(context.Background(), `#Get & {$params: name: "db"}`)
	require.ErrorContains(t, err, "namespace is required")
}

// continued is a cluster with more to give than one page.
type continued struct{ client.Client }

func (c continued) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if err := c.Client.List(ctx, l, opts...); err != nil {
		return err
	}
	l.SetContinue("more")
	return nil
}

func TestAListCutShortByTheClusterIsRefused(t *testing.T) {
	r := Reader{Client: continued{newCluster(t)}}
	_, err := r.List(in("team-a"), configread.ListVars{Namespace: "team-a"})
	require.ErrorContains(t, err, "namespace team-a has more than 500")
	_, err = r.Templates(in("team-a"), configread.TemplatesVars{Namespace: "vela-system"})
	require.ErrorContains(t, err, "namespace vela-system has more than 500")
}

// What a source keeps is not found one by one either, as the lists leave it out.
func TestWhatSourcesKeepIsNotFound(t *testing.T) {
	ofSource := map[string]string{types.LabelSourceDefinitionName: "s"}
	newCluster(t,
		crTemplate("team-a", "generated", func(ct *configv1alpha1.ConfigTemplate) { ct.Labels = ofSource }),
		cr("team-a", "kept", "team-a", "generated", func(c *configv1alpha1.Config) { c.Labels = ofSource }))
	for _, src := range []string{`#Get & {$params: name: "kept"}`, `#Template & {$params: {name: "generated", namespace: "team-a"}}`} {
		v, err := eval(in("team-a"), src)
		require.NoError(t, err, src)
		found, err := v.LookupPath(cue.ParsePath("found")).Bool()
		require.NoError(t, err, src)
		require.False(t, found, src)
	}
}

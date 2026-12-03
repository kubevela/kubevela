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

package appfile

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

// These tests drive ResolveCrateType against a fake API server. The
// parse-only cases live in type_resolution_test.go.

const appNS = "team-a"

// stampedLabels are what the crate render service stamps on every definition
// it installs for crate/apiVersion/name.
func stampedLabels(crate, apiVersion, name string) map[string]string {
	return map[string]string{
		types.LabelDefinitionCrate:           crate,
		types.LabelDefinitionCrateAPIVersion: apiVersion,
		types.LabelDefinitionName:            name,
	}
}

// definitionOf returns a definition object of the kind capType resolves, so
// one table can cover every list and get branch.
func definitionOf(capType types.CapType, ns, name string, labels map[string]string) client.Object {
	meta := metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}
	switch capType {
	case types.TypeTrait:
		return &v1beta1.TraitDefinition{ObjectMeta: meta}
	case types.TypePolicy:
		return &v1beta1.PolicyDefinition{ObjectMeta: meta}
	case types.TypeWorkflowStep:
		return &v1beta1.WorkflowStepDefinition{ObjectMeta: meta}
	case types.TypeWorkload:
		return &v1beta1.WorkloadDefinition{ObjectMeta: meta}
	case types.TypeSource:
		return &v1beta1.SourceDefinition{ObjectMeta: meta}
	default:
		return &v1beta1.ComponentDefinition{ObjectMeta: meta}
	}
}

// crateDefinitionOf returns a definition carrying the full identity the crate
// render service stamps.
func crateDefinitionOf(capType types.CapType, ns, crate, apiVersion, name string) client.Object {
	obj := definitionOf(capType, ns, naming.DefinitionName(crate, apiVersion, name), naming.IdentityLabels(crate, apiVersion, name))
	obj.SetAnnotations(map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)})
	switch d := obj.(type) {
	case *v1beta1.ComponentDefinition:
		d.Spec.Crate, d.Spec.APIVersion = crate, apiVersion
	case *v1beta1.TraitDefinition:
		d.Spec.Crate, d.Spec.APIVersion = crate, apiVersion
	case *v1beta1.PolicyDefinition:
		d.Spec.Crate, d.Spec.APIVersion = crate, apiVersion
	case *v1beta1.WorkflowStepDefinition:
		d.Spec.Crate, d.Spec.APIVersion = crate, apiVersion
	case *v1beta1.SourceDefinition:
		d.Spec.Crate, d.Spec.APIVersion = crate, apiVersion
	}
	return obj
}

// The identity keys in pkg/crate/naming restate apis/types; they must agree.
func TestNamingKeysMatchTheAPITypes(t *testing.T) {
	assert.Equal(t, types.LabelDefinitionCrate, naming.LabelCrateKey)
	assert.Equal(t, types.LabelDefinitionCrateAPIVersion, naming.LabelAPIVersionKey)
	assert.Equal(t, types.LabelDefinitionName, naming.LabelNameKey)
	assert.Equal(t, types.AnnoDefinitionCrateFullName, naming.AnnoFullNameKey)
	assert.Equal(t, types.LabelDefinitionReplacesPrefix, naming.LabelReplacesPrefix)
	assert.Equal(t, types.AnnoDefinitionReplaces, naming.AnnoReplacesKey)
}

func resolutionClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func appCtx() context.Context {
	return oamutil.SetNamespaceInCtx(context.Background(), appNS)
}

// faultyReader fails the calls a test says to fail and delegates the rest.
type faultyReader struct {
	client.Reader
	getErr error
	// listErr is consulted per List call with its options.
	listErr func(opts []client.ListOption) error
}

func (f faultyReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if f.getErr != nil {
		return f.getErr
	}
	return f.Reader.Get(ctx, key, obj, opts...)
}

func (f faultyReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if f.listErr != nil {
		if err := f.listErr(opts); err != nil {
			return err
		}
	}
	return f.Reader.List(ctx, list, opts...)
}

func TestParseTypeRef_Form3InvalidAPIVersion(t *testing.T) {
	_, _, _, _, err := parseTypeRef("s3/latest/bucket")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"latest" is not a line`)
}

func TestResolveCrateTypeRejectsAnUnparsableReference(t *testing.T) {
	_, err := ResolveCrateType(appCtx(), resolutionClient(t), "a/b/c/d", types.TypeComponentDefinition)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "<crate>/<line>/<name>")
}

func TestResolveCrateTypeForm3(t *testing.T) {
	capType := types.TypeComponentDefinition

	t.Run("an absent definition gives the derived name for the caller to report", func(t *testing.T) {
		got, err := ResolveCrateType(appCtx(), resolutionClient(t), "s3/v1/bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, naming.DefinitionName("s3", "v1", "bucket"), got)
	})

	t.Run("a fully stamped definition resolves", func(t *testing.T) {
		cli := resolutionClient(t, crateDefinitionOf(capType, oam.SystemDefinitionNamespace, "s3", "v1", "bucket"))
		got, err := ResolveCrateType(appCtx(), cli, "s3/v1/bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "s3-v1-bucket", got)
	})

	t.Run("a legacy definition at the derived name is refused", func(t *testing.T) {
		cli := resolutionClient(t, definitionOf(capType, oam.SystemDefinitionNamespace, "s3-v1-bucket", nil))
		_, err := ResolveCrateType(appCtx(), cli, "s3/v1/bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `definition "s3-v1-bucket" is not in a crate`)
	})

	t.Run("a hyphen clash names the crate the definition belongs to", func(t *testing.T) {
		// a/v1/b-v1-c and a-v1-b/v1/c both derive a-v1-b-v1-c.
		cli := resolutionClient(t, crateDefinitionOf(capType, appNS, "a-v1-b", "v1", "c"))
		got, err := ResolveCrateType(appCtx(), cli, "a-v1-b/v1/c", capType)
		require.NoError(t, err)
		assert.Equal(t, "a-v1-b-v1-c", got)

		_, err = ResolveCrateType(appCtx(), cli, "a/v1/b-v1-c", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `type "a/v1/b-v1-c" names definition "a-v1-b-v1-c", which is a-v1-b/v1/c`)
	})

	t.Run("an incomplete stamp is refused", func(t *testing.T) {
		def := crateDefinitionOf(capType, appNS, "s3", "v1", "bucket")
		def.SetAnnotations(nil)
		_, err := ResolveCrateType(appCtx(), resolutionClient(t, def), "s3/v1/bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "crate-full-name is missing")
	})

	t.Run("a failed get is reported", func(t *testing.T) {
		boom := errors.New("apiserver unavailable")
		_, err := ResolveCrateType(appCtx(), faultyReader{Reader: resolutionClient(t), getErr: boom}, "s3/v1/bucket", capType)
		assert.ErrorIs(t, err, boom)
	})
}

func TestResolveCrateTypeRejectsTwoSegmentReferencesEverywhere(t *testing.T) {
	for _, capType := range []types.CapType{
		types.TypeComponentDefinition, types.TypeWorkload, types.TypeTrait,
		types.TypePolicy, types.TypeWorkflowStep, types.TypeSource,
	} {
		t.Run(string(capType), func(t *testing.T) {
			_, err := ResolveCrateType(appCtx(), resolutionClient(t), "v1/bucket", capType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "has two segments; write a definition name, or <crate>/<line>/<name>")
			assert.NotContains(t, err.Error(), "Form")
		})
	}
}

func TestResolveCrateTypeForm1(t *testing.T) {
	capType := types.TypeComponentDefinition

	t.Run("a legacy definition wins and is returned unchanged", func(t *testing.T) {
		cli := resolutionClient(t,
			definitionOf(capType, oam.SystemDefinitionNamespace, "bucket", nil),
			crateDefinitionOf(capType, appNS, "s3", "v1", "bucket"),
		)
		got, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "bucket", got)
	})

	t.Run("an exact-name crate-backed definition is refused toward Form 3", func(t *testing.T) {
		crateBacked := &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "bucket", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.ComponentDefinitionSpec{Crate: "s3", APIVersion: "v1"},
		}
		_, err := ResolveCrateType(appCtx(), resolutionClient(t, crateBacked), "bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `crate-backed definition`)
		assert.Contains(t, err.Error(), `write <crate>/<line>/<name>`)
	})

	t.Run("a crate-backed definition of that short name is named in the error, not resolved", func(t *testing.T) {
		cli := resolutionClient(t, crateDefinitionOf(capType, appNS, "s3", "v1", "bucket"))
		_, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `no definition named "bucket"; crate-backed definitions of that name: s3/v1/bucket`)
		assert.Contains(t, err.Error(), "write <crate>/<line>/<name>")
	})

	t.Run("every crate offering the short name is listed", func(t *testing.T) {
		cli := resolutionClient(t,
			crateDefinitionOf(capType, appNS, "s3", "v1", "bucket"),
			crateDefinitionOf(capType, oam.SystemDefinitionNamespace, "gcs", "v1", "bucket"),
		)
		_, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gcs/v1/bucket, s3/v1/bucket")
	})

	t.Run("a definition with only the name label never stands in for another name", func(t *testing.T) {
		cli := resolutionClient(t, definitionOf(capType, appNS, "hand-labeled-bucket", map[string]string{types.LabelDefinitionName: "bucket"}))
		got, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "bucket", got, "the caller's own lookup reports the not-found")
	})

	t.Run("namespaces other than the app's and vela-system are not searched", func(t *testing.T) {
		cli := resolutionClient(t, crateDefinitionOf(capType, "platform-crates", "s3", "v1", "bucket"))
		got, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "bucket", got)
	})

	t.Run("the same crate in both namespaces is listed once", func(t *testing.T) {
		cli := resolutionClient(t, crateDefinitionOf(capType, oam.SystemDefinitionNamespace, "s3", "v1", "bucket"))
		_, err := ResolveCrateType(context.Background(), cli, "bucket", capType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "of that name: s3/v1/bucket;")
	})

	t.Run("no definition at all returns the name for the caller to report", func(t *testing.T) {
		got, err := ResolveCrateType(appCtx(), resolutionClient(t), "bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "bucket", got)
	})

	t.Run("a failed get other than not-found is reported", func(t *testing.T) {
		boom := errors.New("apiserver unavailable")
		_, err := ResolveCrateType(appCtx(), faultyReader{Reader: resolutionClient(t), getErr: boom}, "bucket", capType)
		assert.ErrorIs(t, err, boom)
	})

	t.Run("a failed label search only loses the hint", func(t *testing.T) {
		cli := faultyReader{Reader: resolutionClient(t), listErr: func([]client.ListOption) error { return errors.New("list refused") }}
		got, err := ResolveCrateType(appCtx(), cli, "bucket", capType)
		require.NoError(t, err)
		assert.Equal(t, "bucket", got)
	})
}

// TestResolveCrateTypeCoversEveryDefinitionKind runs the Form 1 legacy get
// and the Form 1 label listing for each capability type, so the per-kind
// branches of definitionObjectFor and listCrateDefinitions are all taken.
func TestResolveCrateTypeCoversEveryDefinitionKind(t *testing.T) {
	for _, capType := range []types.CapType{
		types.TypeComponentDefinition, types.TypeWorkload, types.TypeTrait,
		types.TypePolicy, types.TypeWorkflowStep, types.TypeSource,
	} {
		t.Run(string(capType), func(t *testing.T) {
			cli := resolutionClient(t,
				definitionOf(capType, oam.SystemDefinitionNamespace, "legacy", nil),
				crateDefinitionOf(capType, appNS, "kit", "v1", "thing"),
			)

			got, err := ResolveCrateType(appCtx(), cli, "legacy", capType)
			require.NoError(t, err)
			assert.Equal(t, "legacy", got)

			_, err = ResolveCrateType(appCtx(), cli, "thing", capType)
			require.Error(t, err, "a bare name is never resolved to a crate-backed definition")
			assert.Contains(t, err.Error(), "kit/v1/thing")

			require.NoError(t, DefinitionExists(appCtx(), cli, "kit-v1-thing", capType))

			_, err = ResolveCrateType(appCtx(), cli, "v1/thing", capType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "has two segments; write a definition name, or <crate>/<line>/<name>")
		})
	}
}

func TestDefinitionExists(t *testing.T) {
	capType := types.TypeTrait
	cli := resolutionClient(t, definitionOf(capType, oam.SystemDefinitionNamespace, "s3-v1-note", stampedLabels("s3", "v1", "note")))

	assert.NoError(t, DefinitionExists(appCtx(), cli, "s3-v1-note", capType))

	err := DefinitionExists(appCtx(), cli, "s3-v1-gauge", capType)
	require.Error(t, err)
	assert.Equal(t, `definition "s3-v1-gauge" not found: ensure the crate is installed`, err.Error())

	boom := errors.New("apiserver unavailable")
	err = DefinitionExists(appCtx(), faultyReader{Reader: cli, getErr: boom}, "s3-v1-note", capType)
	assert.ErrorIs(t, err, boom, "only not-found gets the friendly wording")
}

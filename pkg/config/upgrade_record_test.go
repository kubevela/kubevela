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

package config

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	k8sscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestUpgradeEvidenceSecretUnchanged(t *testing.T) {
	upgrade := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	legacy := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "tenant", Name: "cfg", UID: k8stypes.UID("u1"),
			CreationTimestamp: metav1.NewTime(upgrade.Add(-time.Hour)),
			Labels:            map[string]string{types.LabelConfigCatalog: types.VelaCoreConfig, types.LabelConfigType: "tpl"},
			Annotations:       map[string]string{types.AnnotationConfigTemplateNamespace: "team"},
		},
		Data: map[string][]byte{SaveObjectReferenceKey: []byte(`[]`)},
	}
	evidence := NewUpgradeEvidence(upgrade, map[string]string{"tenant.cfg": LegacySecretDigest(legacy)})
	assert.True(t, evidence.SecretUnchanged(legacy))

	changed := func(edit func(*corev1.Secret)) *corev1.Secret {
		s := legacy.DeepCopy()
		edit(s)
		return s
	}
	for name, s := range map[string]*corev1.Secret{
		"objects-reference edited":  changed(func(s *corev1.Secret) { s.Data[SaveObjectReferenceKey] = []byte(`[{"kind":"ResourceQuota"}]`) }),
		"rebound to another tpl":    changed(func(s *corev1.Secret) { s.Labels[types.LabelConfigType] = "other" }),
		"template namespace moved":  changed(func(s *corev1.Secret) { s.Annotations[types.AnnotationConfigTemplateNamespace] = "elsewhere" }),
		"deleted and created again": changed(func(s *corev1.Secret) { s.UID = "u2" }),
		"created after the upgrade": changed(func(s *corev1.Secret) { s.CreationTimestamp = metav1.NewTime(upgrade) }),
		"not in the record":         changed(func(s *corev1.Secret) { s.Name = "other" }),
	} {
		assert.False(t, evidence.SecretUnchanged(s), name)
	}
	unchanged := changed(func(s *corev1.Secret) {
		s.Annotations[types.AnnotationConfigAdoptBy] = "cfg"
		s.OwnerReferences = []metav1.OwnerReference{{Name: "cfg"}}
		s.ManagedFields = nil
	})
	assert.True(t, evidence.SecretUnchanged(unchanged), "migration's own marks are not in the digest")
	assert.False(t, NewUpgradeEvidence(upgrade, nil).SecretUnchanged(legacy), "no record verifies nothing")
	assert.False(t, UpgradeEvidence{}.SecretUnchanged(legacy))
}

func TestRecordUpgrade(t *testing.T) {
	ctx := context.Background()
	upgrade := time.Now().Add(time.Hour)
	savedDate, savedRecord := ConfigKindCreated, LoadUpgradeRecord
	ConfigKindCreated = func(context.Context, client.Reader) (time.Time, error) { return upgrade, nil }
	LoadUpgradeRecord = realLoadUpgradeRecord
	t.Cleanup(func() { ConfigKindCreated, LoadUpgradeRecord = savedDate, savedRecord })
	created := metav1.NewTime(upgrade.Add(-2 * time.Hour))
	written := metav1.NewTime(upgrade.Add(-time.Hour))
	var objs []client.Object
	// enough Secrets for more than one shard
	n := upgradeRecordShardBytes/100 + 10
	for i := range n {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: "tenant", Name: fmt.Sprintf("config-with-a-long-enough-name-%06d", i), UID: k8stypes.UID(fmt.Sprint(i)),
			CreationTimestamp: created,
			Labels:            map[string]string{types.LabelConfigCatalog: types.VelaCoreConfig},
		}})
	}
	// the fake client keeps no managedFields: give the listed Secrets a 1.11 write
	cli := interceptor.NewClient(fake.NewClientBuilder().WithScheme(k8sscheme.Scheme).WithObjects(objs...).Build(), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if secrets, ok := list.(*corev1.SecretList); ok {
				for i := range secrets.Items {
					secrets.Items[i].ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubevela", Operation: metav1.ManagedFieldsOperationUpdate,
						APIVersion: "v1", Time: &written, FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:data":{}}`)}}}
				}
			}
			return nil
		},
	})

	_, err := realLoadUpgradeRecord(ctx, cli)
	require.True(t, errors.Is(err, ErrNoUpgradeRecord))
	evidence, err := ReadUpgradeEvidence(ctx, cli)
	require.ErrorIs(t, err, ErrNoUpgradeRecord)
	assert.Equal(t, upgrade, evidence.Cutoff, "the date is returned for a caller the operator vouched for")

	require.NoError(t, RecordUpgrade(ctx, cli))
	var index corev1.ConfigMap
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: UpgradeRecordName}, &index))
	assert.NotEqual(t, "1", index.Data[upgradeRecordShards], "the record is sharded")
	recorded, err := realLoadUpgradeRecord(ctx, cli)
	require.NoError(t, err)
	assert.Len(t, recorded, n)

	// a later start does not take the record again
	first := objs[0].(*corev1.Secret)
	first.Data = map[string][]byte{"x": []byte("after")}
	require.NoError(t, cli.Update(ctx, first))
	require.NoError(t, RecordUpgrade(ctx, cli))
	again, err := realLoadUpgradeRecord(ctx, cli)
	require.NoError(t, err)
	assert.Equal(t, recorded, again)
}

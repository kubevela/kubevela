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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestLegacySecretPredates(t *testing.T) {
	upgrade := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	before, after := metav1.NewTime(upgrade.Add(-24*time.Hour)), metav1.NewTime(upgrade.Add(time.Hour))
	entry := func(manager string, at metav1.Time, fields string) metav1.ManagedFieldsEntry {
		return metav1.ManagedFieldsEntry{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, Time: &at,
			FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(fields)}}
	}
	const legacyWrite = `{"f:data":{".":{},"f:input-properties":{},"f:objects-reference":{}},"f:metadata":{"f:annotations":{"f:config.oam.dev/template-namespace":{}},"f:labels":{"f:config.oam.dev/catalog":{},"f:config.oam.dev/type":{}}}}`
	secret := func(created metav1.Time, entries ...metav1.ManagedFieldsEntry) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created, ManagedFields: entries}}
	}

	assert.True(t, LegacySecretPredates(secret(before, entry("kubevela", before, legacyWrite)), upgrade), "written by 1.11, untouched since")
	assert.True(t, LegacySecretPredates(secret(before,
		entry("kubevela", before, legacyWrite),
		entry("kubevela-config-migration", after, `{"f:metadata":{"f:annotations":{"f:config.oam.dev/adopt-by":{}},"f:ownerReferences":{}}}`),
	), upgrade), "migration's own marks touch no binding field")

	assert.False(t, LegacySecretPredates(secret(after, entry("kubevela", after, legacyWrite)), upgrade), "created after the upgrade")
	assert.False(t, LegacySecretPredates(secret(before), upgrade), "no write history: cannot be dated")
	assert.False(t, LegacySecretPredates(secret(before, entry("kubevela", before, legacyWrite)), time.Time{}), "the upgrade could not be dated")
	for name, fields := range map[string]string{
		"objects-reference edited":   `{"f:data":{"f:objects-reference":{}}}`,
		"properties edited":          `{"f:data":{"f:input-properties":{}}}`,
		"template namespace changed": `{"f:metadata":{"f:annotations":{"f:config.oam.dev/template-namespace":{}}}}`,
		"template name changed":      `{"f:metadata":{"f:labels":{"f:config.oam.dev/type":{}}}}`,
		"fields that do not parse":   `not json`,
	} {
		// whatever manager the writer names, even the migration's: the server stamps the time
		for _, manager := range []string{"kubectl-edit", "kubevela", "kubevela-config-migration"} {
			assert.False(t, LegacySecretPredates(secret(before, entry("kubevela", before, legacyWrite), entry(manager, after, fields)), upgrade), "%s by %s", name, manager)
		}
	}
	assert.True(t, LegacySecretPredates(secret(before, entry("kubevela", before, legacyWrite),
		entry("kubectl-label", after, `{"f:metadata":{"f:labels":{"f:team":{}}}}`)), upgrade), "an unrelated label added since")
}

func TestLegacyOutputAdoptable(t *testing.T) {
	upgrade := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	secretCreated := upgrade.Add(-24 * time.Hour)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(secretCreated)}}
	at := func(t time.Time) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(t)}}
	}
	assert.True(t, LegacyOutputAdoptable(secret, at(secretCreated.Add(time.Second)), upgrade, false))
	assert.False(t, LegacyOutputAdoptable(secret, at(secretCreated.Add(-time.Second)), upgrade, true), "older than the Secret, vouched or not")
	assert.False(t, LegacyOutputAdoptable(secret, at(upgrade.Add(time.Second)), upgrade, false), "created after the upgrade")
	assert.True(t, LegacyOutputAdoptable(secret, at(upgrade.Add(time.Second)), upgrade, true), "the operator vouched")
	assert.False(t, LegacyOutputAdoptable(secret, at(secretCreated.Add(time.Second)), time.Time{}, false), "the upgrade could not be dated")
}

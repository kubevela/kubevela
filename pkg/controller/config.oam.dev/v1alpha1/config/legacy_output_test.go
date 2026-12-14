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

func TestAdoptableLegacyOutput(t *testing.T) {
	secretCreated := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	legacySecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "cfg", CreationTimestamp: secretCreated}}
	refs := []corev1.ObjectReference{{APIVersion: "v1", Kind: "ConfigMap", Namespace: "tenant", Name: "out"}}
	desired := &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "out"}}
	upgrade := secretCreated.Add(time.Hour)
	existingAt := func(ts metav1.Time) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "out", UID: "u", CreationTimestamp: ts}}
	}

	assert.True(t, adoptableLegacyOutput(existingAt(metav1.NewTime(secretCreated.Add(time.Second))), desired, refs, legacySecret, upgrade), "written after the Secret, as the legacy factory writes outputs")
	assert.True(t, adoptableLegacyOutput(existingAt(secretCreated), desired, refs, legacySecret, upgrade), "in the Secret's second")
	assert.False(t, adoptableLegacyOutput(existingAt(metav1.NewTime(secretCreated.Add(-time.Minute))), desired, refs, legacySecret, upgrade), "there before the config: objects-reference naming it is no evidence")
	assert.False(t, adoptableLegacyOutput(existingAt(metav1.NewTime(secretCreated.Add(time.Second))), desired, nil, legacySecret, upgrade), "not listed")
	assert.False(t, adoptableLegacyOutput(existingAt(metav1.NewTime(upgrade.Add(time.Second))), desired, refs, legacySecret, upgrade), "created after the upgrade: not a 1.11 KubeVela's output")
	assert.False(t, adoptableLegacyOutput(existingAt(metav1.NewTime(secretCreated.Add(time.Second))), desired, refs, legacySecret, time.Time{}), "the upgrade could not be dated")
}

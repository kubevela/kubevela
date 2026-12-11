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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
)

// The upgrade record is what the legacy config Secrets held when 1.12 first started: a digest
// of each one's binding (the labels and annotation naming its template) and its data
// (objects-reference, the properties, the rendered values). The first 1.12 controller writes
// it to vela-system, where a tenant cannot write, and never rewrites it. Migration and the
// Config controller take what a legacy Secret says only while it still matches the record:
// a write since, by anyone and however its managedFields are dated, changes the digest.
//
// The record is a set of shard ConfigMaps and an index written after them, so a record cut
// short by a restart is never read; the next start writes it again.

const (
	// UpgradeRecordName is the index ConfigMap: it names the shards and when it was taken.
	UpgradeRecordName = "config-upgrade-record"
	// LabelUpgradeRecord marks the index and the shards.
	LabelUpgradeRecord = "config.oam.dev/upgrade-record"

	upgradeRecordShards = "shards"
	upgradeRecordTaken  = "taken"
	upgradeRecordCutoff = "cutoff"
	// upgradeRecordShardBytes keeps a shard well under the 1MiB object limit
	upgradeRecordShardBytes = 512 * 1024
)

// UpgradeEvidence is what migration takes a legacy config on: when the upgrade happened
// (ConfigKindCreated) and the upgrade record. Its zero value is no evidence at all.
type UpgradeEvidence struct {
	// Cutoff dates the upgrade; zero when the Config CRD could not be read.
	Cutoff time.Time
	// recorded maps a legacy Secret (recordKey) to its digest when the record was taken;
	// nil when there is no record.
	recorded map[string]string
}

// NewUpgradeEvidence is evidence of an upgrade at cutoff with the record recorded.
func NewUpgradeEvidence(cutoff time.Time, recorded map[string]string) UpgradeEvidence {
	return UpgradeEvidence{Cutoff: cutoff, recorded: recorded}
}

// SecretUnchanged reports a legacy config Secret created before the upgrade whose binding and
// data are as the upgrade record has them. A Secret the record does not hold, or any Secret
// when there is no record, is not.
func (e UpgradeEvidence) SecretUnchanged(secret *corev1.Secret) bool {
	if e.Cutoff.IsZero() || e.recorded == nil || !secret.CreationTimestamp.Time.Before(e.Cutoff) {
		return false
	}
	digest, ok := e.recorded[recordKey(secret)]
	return ok && digest == LegacySecretDigest(secret)
}

// recordKey names a Secret in the record. A namespace holds no dot, so the first one
// separates it from the name; both are valid in a ConfigMap key.
func recordKey(secret metav1.Object) string {
	return secret.GetNamespace() + "." + secret.GetName()
}

// LegacySecretDigest is the digest of what a legacy config Secret says about its binding and
// its outputs: its UID (a Secret deleted and created again is another one), the labels and
// annotation naming its template, and all of its data.
func LegacySecretDigest(secret *corev1.Secret) string {
	payload := struct {
		UID               string            `json:"uid"`
		TemplateNamespace string            `json:"templateNamespace"`
		Type              string            `json:"type"`
		Catalog           string            `json:"catalog"`
		Data              map[string][]byte `json:"data"`
	}{
		UID:               string(secret.UID),
		TemplateNamespace: secret.Annotations[types.AnnotationConfigTemplateNamespace],
		Type:              secret.Labels[types.LabelConfigType],
		Catalog:           secret.Labels[types.LabelConfigCatalog],
		Data:              secret.Data,
	}
	// a struct of strings and a map with sorted keys: Marshal cannot fail and is deterministic
	b, _ := json.Marshal(payload)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// LegacyDigests digests every legacy config Secret that predates cutoff: created before it,
// and, by its managedFields, with no binding field written since (LegacySecretPredates).
// The record is taken a little after the upgrade, or by a later 1.12 release than the first;
// the managedFields check leaves out what was plainly written in between.
func LegacyDigests(ctx context.Context, r client.Reader, cutoff time.Time) (map[string]string, error) {
	var list corev1.SecretList
	if err := r.List(ctx, &list, client.MatchingLabels{types.LabelConfigCatalog: types.VelaCoreConfig}); err != nil {
		return nil, err
	}
	digests := map[string]string{}
	for i := range list.Items {
		secret := &list.Items[i]
		if LegacySecretPredates(secret, cutoff) {
			digests[recordKey(secret)] = LegacySecretDigest(secret)
		}
	}
	return digests, nil
}

// RecordUpgrade writes the upgrade record unless there is one already. It runs on the
// controller, the first 1.12 component to start; a run cut short leaves no index, and the
// next one writes the shards over.
func RecordUpgrade(ctx context.Context, cli client.Client) error {
	index := &corev1.ConfigMap{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: UpgradeRecordName}, index)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to read the config upgrade record: %w", err)
	}
	cutoff, err := ConfigKindCreated(ctx, cli)
	if err != nil {
		return fmt.Errorf("failed to read when the Config CRD was created, which dates the upgrade: %w", err)
	}
	digests, err := LegacyDigests(ctx, cli, cutoff)
	if err != nil {
		return fmt.Errorf("failed to list the legacy config Secrets: %w", err)
	}
	keys := make([]string, 0, len(digests))
	for key := range digests {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var shards []map[string]string
	size := upgradeRecordShardBytes
	for _, key := range keys {
		if size+len(key)+len(digests[key]) > upgradeRecordShardBytes {
			shards = append(shards, map[string]string{})
			size = 0
		}
		shards[len(shards)-1][key] = digests[key]
		size += len(key) + len(digests[key])
	}
	for i, data := range shards {
		shard := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
			Namespace: types.DefaultKubeVelaNS,
			Name:      upgradeRecordShardName(i),
			Labels:    map[string]string{LabelUpgradeRecord: "shard"},
		}, Data: data}
		if err := cli.Create(ctx, shard); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("failed to write the config upgrade record: %w", err)
			}
			// left by a run cut short before its index: this run's is the record
			existing := &corev1.ConfigMap{}
			if err := cli.Get(ctx, client.ObjectKeyFromObject(shard), existing); err != nil {
				return fmt.Errorf("failed to write the config upgrade record: %w", err)
			}
			existing.Labels, existing.Data, existing.BinaryData = shard.Labels, data, nil
			if err := cli.Update(ctx, existing); err != nil {
				return fmt.Errorf("failed to write the config upgrade record: %w", err)
			}
		}
	}
	index = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace: types.DefaultKubeVelaNS,
		Name:      UpgradeRecordName,
		Labels:    map[string]string{LabelUpgradeRecord: "index"},
	}, Data: map[string]string{
		upgradeRecordShards: strconv.Itoa(len(shards)),
		upgradeRecordTaken:  time.Now().UTC().Format(time.RFC3339),
		upgradeRecordCutoff: cutoff.UTC().Format(time.RFC3339),
	}}
	if err := cli.Create(ctx, index); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to write the config upgrade record: %w", err)
	}
	klog.InfoS("recorded the legacy config Secrets as they are at the upgrade", "secrets", len(digests), "shards", len(shards), "upgrade", cutoff)
	return nil
}

func upgradeRecordShardName(i int) string {
	return fmt.Sprintf("%s-%d", UpgradeRecordName, i)
}

// ErrNoUpgradeRecord is a cluster whose 1.12 controller has not written the upgrade record.
// Migration fails then rather than drop every binding it cannot verify for good.
var ErrNoUpgradeRecord = fmt.Errorf("there is no config upgrade record (ConfigMap %s/%s): the 1.12 controller writes it when it starts; start it and migrate again, or migrate with --grandfather-unverified", types.DefaultKubeVelaNS, UpgradeRecordName)

// LoadUpgradeRecord reads the upgrade record, or fails with ErrNoUpgradeRecord. It is a
// variable so test suites, which write their legacy objects after their controller would
// have taken the record, can take it as they read it.
var LoadUpgradeRecord = func(ctx context.Context, r client.Reader) (map[string]string, error) {
	index := &corev1.ConfigMap{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: UpgradeRecordName}, index); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ErrNoUpgradeRecord
		}
		return nil, fmt.Errorf("failed to read the config upgrade record: %w", err)
	}
	n, err := strconv.Atoi(index.Data[upgradeRecordShards])
	if err != nil || n < 0 {
		return nil, fmt.Errorf("the config upgrade record %s/%s does not say how many shards it has", types.DefaultKubeVelaNS, UpgradeRecordName)
	}
	recorded := map[string]string{}
	for i := range n {
		shard := &corev1.ConfigMap{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: upgradeRecordShardName(i)}, shard); err != nil {
			return nil, fmt.Errorf("failed to read the config upgrade record: %w", err)
		}
		maps.Copy(recorded, shard.Data)
	}
	return recorded, nil
}

// ReadUpgradeEvidence reads the upgrade's date and its record. A client refused the CRD, or a
// cluster without it, has no date and so no evidence. A record that cannot be read is an error
// (ErrNoUpgradeRecord when there is none), returned with the date: a caller the operator
// vouched for needs only that.
func ReadUpgradeEvidence(ctx context.Context, r client.Reader) (UpgradeEvidence, error) {
	cutoff, err := ConfigKindCreated(ctx, r)
	if err != nil {
		if !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
			return UpgradeEvidence{}, fmt.Errorf("failed to read when the Config CRD was created, which dates the upgrade: %w", err)
		}
		klog.InfoS("the Config CRD's creation time cannot be read; no legacy config is verified", "err", err)
		return UpgradeEvidence{}, nil
	}
	recorded, err := LoadUpgradeRecord(ctx, r)
	if err != nil {
		return UpgradeEvidence{Cutoff: cutoff}, err
	}
	return UpgradeEvidence{Cutoff: cutoff, recorded: recorded}, nil
}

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

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Each ConfigMap is published whether or not the other can be.
func TestPublishControllerFactsPublishesEachAlone(t *testing.T) {
	failing := func(name string) client.Client {
		return fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if key.Name == name {
					return errors.New("forbidden")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
	}
	for failed, published := range map[string]string{
		features.FeatureGatesConfigMapName: features.SettingsConfigMapName,
		features.SettingsConfigMapName:     features.FeatureGatesConfigMapName,
	} {
		cli := failing(failed)
		publishControllerFacts(context.Background(), cli)
		require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: oam.SystemDefinitionNamespace, Name: published}, &corev1.ConfigMap{}),
			"%s is published when %s fails", published, failed)
	}
}

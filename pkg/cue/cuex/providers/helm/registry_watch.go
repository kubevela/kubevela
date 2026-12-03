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

package helm

import (
	"context"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/helmregistry"
)

// registryWatch holds the Helm registry ConfigMap as a watch keeps it. Every
// helmchart render looks the registries up, public charts included, and the
// provider's client reads the API server directly, so without the watch each
// render is a read.
var registryWatch struct {
	sync.RWMutex
	lister corev1listers.ConfigMapNamespaceLister
	synced cache.InformerSynced
	stop   context.CancelFunc
	// generation tells the watch that is published from one that replaced it.
	generation uint64
}

// WatchRegistries starts watching the Helm registry ConfigMap until ctx ends.
// vela-core calls it at startup. It does not wait for the first list: until the
// watch has synced, and in processes that never start it (the CLI), renders read
// the registries directly as before. A registry that is added or changed reaches
// renders once the watch sees it, which is usually well under a second.
func WatchRegistries(ctx context.Context, cs kubernetes.Interface) {
	ctx, stop := context.WithCancel(ctx)
	factory := informers.NewSharedInformerFactoryWithOptions(cs, 0,
		informers.WithNamespace(types.DefaultKubeVelaNS),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.FieldSelector = fields.OneTermEqualSelector("metadata.name", helmregistry.ConfigMapName).String()
		}))
	configMaps := factory.Core().V1().ConfigMaps()
	synced := configMaps.Informer().HasSynced
	lister := configMaps.Lister().ConfigMaps(types.DefaultKubeVelaNS)
	factory.Start(ctx.Done())

	registryWatch.Lock()
	if registryWatch.stop != nil {
		registryWatch.stop()
	}
	registryWatch.generation++
	generation := registryWatch.generation
	registryWatch.lister, registryWatch.synced, registryWatch.stop = lister, synced, stop
	registryWatch.Unlock()

	// A watch that has ended no longer follows changes, so renders read directly
	// again, unless a newer watch has taken its place.
	go func() {
		<-ctx.Done()
		registryWatch.Lock()
		defer registryWatch.Unlock()
		if registryWatch.generation == generation {
			registryWatch.lister, registryWatch.synced, registryWatch.stop = nil, nil, nil
		}
	}()
}

// stopRegistryWatch stops a watch WatchRegistries started, so renders read directly again.
func stopRegistryWatch() {
	registryWatch.Lock()
	defer registryWatch.Unlock()
	if registryWatch.stop != nil {
		registryWatch.stop()
	}
	registryWatch.lister, registryWatch.synced, registryWatch.stop = nil, nil, nil
}

// listRegistries returns the Helm registries from the watch once it has synced,
// and otherwise reads them with direct.
func listRegistries(ctx context.Context, direct client.Reader) ([]helmregistry.Registry, error) {
	registryWatch.RLock()
	lister, synced := registryWatch.lister, registryWatch.synced
	registryWatch.RUnlock()
	if lister == nil || !synced() {
		return helmregistry.List(ctx, direct)
	}
	cm, err := lister.Get(helmregistry.ConfigMapName)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return helmregistry.Parse(cm)
}

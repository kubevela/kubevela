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
	"fmt"
	"reflect"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// providerMaps returns every map reachable from the provider without following a pointer: its
// own fields and those of the structs it holds by value, keyed by their field path.
func providerMaps(v reflect.Value, path string, out map[string]reflect.Value) {
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		if path != "" {
			name = path + "." + name
		}
		switch f.Kind() {
		case reflect.Map:
			out[name] = f
		case reflect.Struct:
			providerMaps(f, name, out)
		}
	}
}

var _ = Describe("per-release state on the provider", func() {
	// The provider is a process-wide singleton and release names, namespaces and manifests are
	// tenant-chosen, so any per-release state it keeps must be bounded and released. A plain Go
	// map on the provider is neither: every per-key store belongs in a bounded LRU. The
	// exceptions are maps whose entries live only while an operation is in flight (the release
	// locks, and the chart fetches singleflight is joining); the next spec checks they are empty
	// again afterwards.
	inFlightOnly := []string{"releaseLocks.locks", "chartFlight.m"}
	It("holds no plain map fields", func() {
		maps := map[string]reflect.Value{}
		providerMaps(reflect.ValueOf(Provider{}), "", maps)
		for name := range maps {
			Expect(inFlightOnly).To(ContainElement(name),
				"Provider.%s is an unbounded map; keep per-release state in a bounded store", name)
		}
		Expect(maps).To(HaveKey("releaseLocks.locks"), "the walk reaches nested structs")
	})

	It("installs many distinct releases without retaining their manifests or locks", func() {
		cfg := fakeActionConfig()
		p := installProviderWithFake(cfg)
		for i := range 50 {
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"),
				fmt.Sprintf("rel-%d", i), "ns", map[string]interface{}{}, nil, nil)
			Expect(err).NotTo(HaveOccurred())
		}
		// A release's lock is given back by the operation's goroutine just after the caller has
		// its result, so wait for the lock map to drain, reading it under its own mutex.
		Eventually(func() int {
			p.releaseLocks.mu.Lock()
			defer p.releaseLocks.mu.Unlock()
			return len(p.releaseLocks.locks)
		}).Should(BeZero(), "Provider.releaseLocks.locks grew with the releases installed")
		maps := map[string]reflect.Value{}
		providerMaps(reflect.ValueOf(p).Elem(), "", maps)
		for name, m := range maps {
			if name == "releaseLocks.locks" {
				continue
			}
			Expect(m.Len()).To(BeZero(), "Provider.%s grew with the releases installed", name)
		}
	})
})

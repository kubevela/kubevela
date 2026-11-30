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

package service

import (
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/pkg/crate"
	velaversion "github.com/oam-dev/kubevela/version"
)

// ClusterInfo reads what a crate's conditions see as context.cluster: the
// hub's Kubernetes version and this KubeVela's version.
func ClusterInfo(cfg *rest.Config) (crate.Cluster, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return crate.Cluster{}, fmt.Errorf("read the cluster version: %w", err)
	}
	v, err := dc.ServerVersion()
	if err != nil {
		return crate.Cluster{}, fmt.Errorf("read the cluster version: %w", err)
	}
	return clusterFrom(v), nil
}

func clusterFrom(v *version.Info) crate.Cluster {
	return crate.Cluster{
		KubernetesVersion: crate.Version{Major: leadingInt(v.Major), Minor: leadingInt(v.Minor), GitVersion: v.GitVersion},
		VelaVersion:       velaversion.VelaVersion,
	}
}

// leadingInt reads the number a discovery version field starts with; managed
// clusters report minors such as "31+".
func leadingInt(s string) int {
	end := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	if end >= 0 {
		s = s[:end]
	}
	n, _ := strconv.Atoi(s)
	return n
}

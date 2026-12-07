/*
Copyright 2022 The KubeVela Authors.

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

package model

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd/api"
	metrics "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/utils/helm"
	clicommon "github.com/oam-dev/kubevela/references/common"
	"github.com/oam-dev/kubevela/version"
)

// Info is system info struct
type Info struct {
	config *api.Config
}

const (
	// Unknown info
	Unknown = "UNKNOWN"
	// VelaSystemNS is the namespace of vela-system, which is the namespace of vela-core and vela-cluster-gateway
	VelaSystemNS = "vela-system"
	// VelaCoreAppName is the app name of vela-core
	VelaCoreAppName = "app.kubernetes.io/name=vela-core"
	// ClusterGatewayAppName is the app name of vela-core
	ClusterGatewayAppName = "app.kubernetes.io/name=vela-core-cluster-gateway"
)

// NewInfo return a new info struct
func NewInfo() *Info {
	info := &Info{}
	k := genericclioptions.NewConfigFlags(true)
	rawConfig, err := k.ToRawKubeConfigLoader().RawConfig()
	if err == nil {
		info.config = &rawConfig
	}
	return info
}

// CurrentContext return current context info
func (i *Info) CurrentContext() string {
	if i.config != nil {
		return i.config.CurrentContext
	}
	return Unknown
}

// ClusterNum return cluster number
func (i *Info) ClusterNum() string {
	if i.config != nil {
		return strconv.Itoa(len(i.config.Clusters))
	}
	return "0"
}

// K8SVersion return k8s version info
func K8SVersion(cfg *rest.Config) string {
	if cfg == nil {
		return Unknown
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return Unknown
	}
	serverVersion, err := c.ServerVersion()
	if err != nil {
		return Unknown
	}
	vStr := fmt.Sprintf("%s.%s", serverVersion.Major, strings.Replace(serverVersion.Minor, "+", "", 1))
	return vStr
}

// VelaCLIVersion return vela cli version info
func VelaCLIVersion() string {
	return version.VelaVersion
}

// VelaCoreVersion return vela core version info
func VelaCoreVersion() string {
	results, err := helm.GetHelmRelease(types.DefaultKubeVelaNS)
	if err != nil {
		return Unknown
	}
	for _, result := range results {
		if result.Chart.ChartFullPath() == types.DefaultKubeVelaChartName {
			return result.Chart.AppVersion()
		}
	}
	return Unknown
}

// GOLangVersion return golang version info
func GOLangVersion() string {
	return runtime.Version()
}

// ApplicationRunningNum returns "<running>/<total>" for the applications
// visible to the client, or N/A if they cannot be listed
func ApplicationRunningNum(ctx context.Context, c client.Client) string {
	apps := v1beta1.ApplicationList{}
	if err := c.List(ctx, &apps); err != nil {
		return clicommon.MetricsNA
	}
	running := 0
	for _, app := range apps.Items {
		if app.Status.Phase == common.ApplicationRunning {
			running++
		}
	}
	return fmt.Sprintf("%d/%d", running, len(apps.Items))
}

// ResourceRatios is the usage of a vela system component relative to its
// requests and limits, as percentages
type ResourceRatios struct {
	CPURequest, CPULimit, MemRequest, MemLimit string
}

var naRatios = ResourceRatios{clicommon.MetricsNA, clicommon.MetricsNA, clicommon.MetricsNA, clicommon.MetricsNA}

// componentRatios sums usage, requests and limits over every pod of a vela
// system component (all replicas in an HA install) that has metrics.
func componentRatios(ctx context.Context, c client.Client, m metrics.Interface, selector string) ResourceRatios {
	if c == nil || m == nil {
		return naRatios
	}
	usages, err := m.MetricsV1beta1().PodMetricses(VelaSystemNS).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil || len(usages.Items) == 0 {
		return naRatios
	}
	sel, err := labels.Parse(selector)
	if err != nil {
		return naRatios
	}
	pods := v1.PodList{}
	if err := c.List(ctx, &pods, client.InNamespace(VelaSystemNS), client.MatchingLabelsSelector{Selector: sel}); err != nil {
		return naRatios
	}
	podByName := make(map[string]*v1.Pod, len(pods.Items))
	for i := range pods.Items {
		podByName[pods.Items[i].Name] = &pods.Items[i]
	}
	var spec clicommon.MetricsLR
	var usage clicommon.MetricsUsage
	matched := 0
	for i := range usages.Items {
		pod, ok := podByName[usages.Items[i].Name]
		if !ok {
			continue
		}
		matched++
		s, u := clicommon.GetPodCPUMemSpecAndUsage(pod, &usages.Items[i])
		spec.Rcpu, spec.Lcpu, spec.Rmem, spec.Lmem = spec.Rcpu+s.Rcpu, spec.Lcpu+s.Lcpu, spec.Rmem+s.Rmem, spec.Lmem+s.Lmem
		usage.CPU, usage.Mem = usage.CPU+u.CPU, usage.Mem+u.Mem
	}
	if matched == 0 {
		return naRatios
	}
	return ResourceRatios{
		CPURequest: clicommon.ToPercentageStr(usage.CPU, spec.Rcpu),
		CPULimit:   clicommon.ToPercentageStr(usage.CPU, spec.Lcpu),
		MemRequest: clicommon.ToPercentageStr(usage.Mem, spec.Rmem),
		MemLimit:   clicommon.ToPercentageStr(usage.Mem, spec.Lmem),
	}
}

// SystemInfo is everything the info board shows
type SystemInfo struct {
	Context         string
	K8SVersion      string
	VelaCLIVersion  string
	VelaCoreVersion string
	ClusterNum      string
	RunningApps     string
	VelaCore        ResourceRatios
	Gateway         ResourceRatios
}

// DefaultInfoTimeout bounds one collection of the info board's data
const DefaultInfoTimeout = 5 * time.Second

// InfoCollector gathers SystemInfo. It builds its clients once and caches
// the versions once they are known, so a refresh costs a few list calls.
type InfoCollector struct {
	client  client.Client
	cfg     *rest.Config
	metrics metrics.Interface
	info    *Info
	timeout time.Duration

	k8sVersion      string
	velaCoreVersion string
	// lookupCoreVersion finds the vela-core version (VelaCoreVersion when
	// nil); coreLookup delivers the result of a lookup still running
	lookupCoreVersion func() string
	coreLookup        chan string
}

// NewInfoCollector returns a collector that uses the given client for
// Kubernetes objects and cfg for the version and metrics APIs
func NewInfoCollector(c client.Client, cfg *rest.Config) *InfoCollector {
	ic := &InfoCollector{client: c, info: NewInfo(), timeout: DefaultInfoTimeout}
	if cfg != nil {
		ic.cfg = rest.CopyConfig(cfg)
		// discovery calls take no context; bound them with a client timeout
		ic.cfg.Timeout = ic.timeout
		if m, err := metrics.NewForConfig(ic.cfg); err == nil {
			ic.metrics = m
		}
	}
	return ic
}

// Collect gathers the current SystemInfo. It never takes much longer than
// the collector's timeout; whatever could not be fetched in time is shown
// as N/A or UNKNOWN.
func (ic *InfoCollector) Collect(ctx context.Context) SystemInfo {
	ctx, cancel := context.WithTimeout(ctx, ic.timeout)
	defer cancel()

	if ic.k8sVersion == "" || ic.k8sVersion == Unknown {
		ic.k8sVersion = K8SVersion(ic.cfg)
	}
	info := SystemInfo{
		Context:        Unknown,
		ClusterNum:     "0",
		K8SVersion:     ic.k8sVersion,
		VelaCLIVersion: VelaCLIVersion(),
		RunningApps:    clicommon.MetricsNA,
		VelaCore:       naRatios,
		Gateway:        naRatios,
	}
	if ic.info != nil {
		info.Context, info.ClusterNum = ic.info.CurrentContext(), ic.info.ClusterNum()
	}
	if ic.client != nil {
		info.RunningApps = ApplicationRunningNum(ctx, ic.client)
	}
	info.VelaCore = componentRatios(ctx, ic.client, ic.metrics, VelaCoreAppName)
	info.Gateway = componentRatios(ctx, ic.client, ic.metrics, ClusterGatewayAppName)
	info.VelaCoreVersion = ic.coreVersion(ctx)
	return info
}

// coreVersion returns the vela-core version, waiting for it no longer than
// ctx allows. The Helm lookup takes no context, so it runs in the
// background; one that is still running when ctx ends is picked up by a
// later call rather than started again.
func (ic *InfoCollector) coreVersion(ctx context.Context) string {
	if ic.velaCoreVersion != "" && ic.velaCoreVersion != Unknown {
		return ic.velaCoreVersion
	}
	if ic.coreLookup == nil {
		lookup := ic.lookupCoreVersion
		if lookup == nil {
			lookup = VelaCoreVersion
		}
		result := make(chan string, 1)
		go func() { result <- lookup() }()
		ic.coreLookup = result
	}
	select {
	case v := <-ic.coreLookup:
		ic.coreLookup = nil
		ic.velaCoreVersion = v
		return v
	case <-ctx.Done():
		return Unknown
	}
}

/*
Copyright 2023 The KubeVela Authors.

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

package options

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"

	oamcontroller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func TestCoreOptions_Flags(t *testing.T) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opt := &CoreOptions{
		ControllerArgs: &oamcontroller.Args{},
	}

	for _, f := range opt.Flags().FlagSets {
		fs.AddFlagSet(f)
	}

	args := []string{
		"--application-re-sync-period=5s",
		"--cluster-metrics-interval=5s",
		"--enable-cluster-gateway=true",
		"--enable-cluster-metrics=true",
		"--enable-leader-election=true",
		"--health-addr=/healthz",
		"--informer-sync-period=3s",
		"--kube-api-burst=500",
		"--kube-api-qps=200",
		"--leader-election-lease-duration=3s",
		"--leader-election-namespace=test-namespace",
		"--leader-election-renew-deadline=5s",
		"--leader-election-retry-period=3s",
		"--log-debug=true",
		"--log-file-max-size=50",
		"--log-file-path=/path/to/log",
		"--max-dispatch-concurrent=5",
		"--max-workflow-failed-backoff-time=30",
		"--max-workflow-step-error-retry-times=5",
		"--max-workflow-wait-backoff-time=5",
		"--metrics-addr=/metrics",
		"--perf-enabled=true",
		"--use-webhook=true",
		"--webhook-cert-dir=/path/to/cert",
		"--webhook-port=8080",
		"--webhook-tls-secret=vela-system/kubevela-vela-core-admission",
		"--webhook-configuration=kubevela-vela-core-admission",
		"--webhook-failure-policy=Fail",
		"--webhook-conversion-crds=applications.core.oam.dev",
		"--cluster-gateway-tls-secret=vela-system/kubevela-vela-core-cluster-gateway-tls-v2",
		"--cluster-gateway-service=vela-system/kubevela-cluster-gateway-service",
	}

	if err := fs.Parse(args); err != nil {
		t.Errorf("Failed to parse args: %v", err)
	}

	expected := &CoreOptions{
		UseWebhook:               true,
		CertDir:                  "/path/to/cert",
		WebhookPort:              8080,
		MetricsAddr:              "/metrics",
		EnableLeaderElection:     true,
		LeaderElectionNamespace:  "test-namespace",
		LogFilePath:              "/path/to/log",
		LogFileMaxSize:           50,
		LogDebug:                 true,
		ControllerArgs:           &oamcontroller.Args{},
		HealthAddr:               "/healthz",
		StorageDriver:            "",
		InformerSyncPeriod:       3 * time.Second,
		QPS:                      200,
		Burst:                    500,
		LeaseDuration:            3 * time.Second,
		RenewDeadLine:            5 * time.Second,
		RetryPeriod:              3 * time.Second,
		EnableClusterGateway:     true,
		EnableClusterMetrics:     true,
		ClusterMetricsInterval:   5 * time.Second,
		WebhookTLSSecret:         "vela-system/kubevela-vela-core-admission",
		WebhookConfigurationName: "kubevela-vela-core-admission",
		WebhookFailurePolicy:     "Fail",
		WebhookConversionCRDs:    []string{"applications.core.oam.dev"},
		ClusterGatewayTLSSecret:  "vela-system/kubevela-vela-core-cluster-gateway-tls-v2",
		ClusterGatewayService:    "vela-system/kubevela-cluster-gateway-service",
	}

	if !cmp.Equal(opt, expected, cmp.AllowUnexported(CoreOptions{})) {
		t.Errorf("Flags() diff: %v", cmp.Diff(opt, expected, cmp.AllowUnexported(CoreOptions{})))
	}
}

func TestCuexOptions_Flags(t *testing.T) {
	pflag.NewFlagSet("test", pflag.ContinueOnError)
	cuex.EnableExternalPackageForDefaultCompiler = false
	cuex.EnableExternalPackageWatchForDefaultCompiler = false

	opts := &CoreOptions{
		ControllerArgs: &oamcontroller.Args{},
	}
	fss := opts.Flags()

	args := []string{
		"--enable-external-package-for-default-compiler=true",
		"--enable-external-package-watch-for-default-compiler=true",
	}
	err := fss.FlagSet("generic").Parse(args)
	if err != nil {
		return
	}

	assert.True(t, cuex.EnableExternalPackageForDefaultCompiler, "The --enable-external-package-for-default-compiler flag should be enabled")
	assert.True(t, cuex.EnableExternalPackageWatchForDefaultCompiler, "The --enable-external-package-watch-for-default-compiler flag should be enabled")
}

// The workflow HTTP bounds flags set the bounds the workflow engine's guard applies.
func TestWorkflowHTTPBoundsFlags(t *testing.T) {
	timeout, bytes := httpguard.MaxRequestTimeout, httpguard.MaxResponseBytes
	t.Cleanup(func() { httpguard.MaxRequestTimeout, httpguard.MaxResponseBytes = timeout, bytes })
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, f := range NewCoreOptions().Flags().FlagSets {
		fs.AddFlagSet(f)
	}
	assert.NoError(t, fs.Parse([]string{"--max-workflow-http-timeout=10s", "--max-workflow-http-response-bytes=2048"}))
	assert.Equal(t, 10*time.Second, httpguard.MaxRequestTimeout)
	assert.Equal(t, int64(2048), httpguard.MaxResponseBytes)
}

// Client cert verification is off unless asked for, so existing installs keep working.
func TestWebhookClientCAFileFlag(t *testing.T) {
	parse := func(args ...string) *CoreOptions {
		opt := NewCoreOptions()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		for _, f := range opt.Flags().FlagSets {
			fs.AddFlagSet(f)
		}
		assert.NoError(t, fs.Parse(args))
		return opt
	}
	assert.Empty(t, parse().WebhookClientCAFile)
	assert.Equal(t, "/etc/k8s-webhook-client-ca/ca.crt", parse("--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt").WebhookClientCAFile)
}

// vela-core takes the render --legacy-* flags, as the chart passes them.
func TestCoreOptions_LegacyRenderFlags(t *testing.T) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	for _, f := range NewCoreOptions().Flags().FlagSets {
		fs.AddFlagSet(f)
	}
	t.Cleanup(func() {
		renderscope.LegacyCrossNamespaceReads, renderscope.LegacyCrossNamespaceWrites = legacy.Off, legacy.Off
		velacuex.LegacyWorkloadReadProviders = legacy.Audit
	})
	assert.Equal(t, legacy.Audit, velacuex.LegacyWorkloadReadProviders, "the 1.10 default")
	assert.NoError(t, fs.Parse([]string{
		"--legacy-cross-namespace-reads=audit",
		"--legacy-cross-namespace-writes=on",
		"--legacy-workload-read-providers=off",
	}))
	assert.Equal(t, legacy.Audit, renderscope.LegacyCrossNamespaceReads)
	assert.Equal(t, legacy.On, renderscope.LegacyCrossNamespaceWrites)
	assert.Equal(t, legacy.Off, velacuex.LegacyWorkloadReadProviders)
}

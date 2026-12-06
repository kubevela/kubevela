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
	"fmt"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	webhookcerts "github.com/oam-dev/kubevela/pkg/webhook/certs"
)

// The SpokeCluster webhook serving cert is managed the way vela-core manages
// its own (--webhook-tls-secret): the cert lives in a Secret this process
// creates or renews, is written to the webhook cert dir, and its CA is set as
// the caBundle of the webhook configurations. The chart renders those with
// failurePolicy Ignore and no caBundle; the policy is raised once the webhook
// server serves.
var (
	webhookCertResyncPeriod   = time.Minute
	webhookCertStartupRetry   = 2 * time.Second
	webhookCertStartupTimeout = 2 * time.Minute
)

// webhookTLSOptions checks the webhook TLS flags and converts them into the
// options for webhookcerts.Ensure.
func webhookTLSOptions(o *options) (webhookcerts.Options, error) {
	namespace, name, ok := strings.Cut(o.webhookTLSSecret, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return webhookcerts.Options{}, fmt.Errorf("invalid --webhook-tls-secret %q, want <namespace>/<name>", o.webhookTLSSecret)
	}
	if o.webhookConfiguration == "" {
		return webhookcerts.Options{}, fmt.Errorf("--webhook-configuration is required with --webhook-tls-secret")
	}
	policy := admissionregistrationv1.FailurePolicyType(o.webhookFailurePolicy)
	if policy != "" && policy != admissionregistrationv1.Fail && policy != admissionregistrationv1.Ignore {
		return webhookcerts.Options{}, fmt.Errorf("invalid --webhook-failure-policy %q, want Fail or Ignore", o.webhookFailurePolicy)
	}
	return webhookcerts.Options{
		SecretNamespace:   namespace,
		SecretName:        name,
		ConfigurationName: o.webhookConfiguration,
		FailurePolicy:     policy,
	}, nil
}

// ensureWebhookTLS makes sure the serving cert is valid, writes it to certDir
// and sets the caBundle of the webhook configurations. It sets the failure
// policy only when applyPolicy is true, which callers pass once the webhook
// server serves: with Fail set earlier, every SpokeCluster write would be
// refused until then.
func ensureWebhookTLS(ctx context.Context, c client.Client, opts webhookcerts.Options, certDir string, applyPolicy bool) error {
	if !applyPolicy {
		opts.FailurePolicy = ""
	}
	res, err := webhookcerts.Ensure(ctx, c, opts)
	if err != nil {
		return err
	}
	changed, err := webhookcerts.WriteFiles(certDir, res)
	if err != nil {
		return err
	}
	if changed {
		klog.InfoS("Wrote the SpokeCluster webhook serving cert", "secret", opts.SecretNamespace+"/"+opts.SecretName, "certDir", certDir)
	}
	return nil
}

// setupWebhookTLS runs ensureWebhookTLS until it succeeds or the startup
// timeout ends, and returns the last error.
func setupWebhookTLS(ctx context.Context, c client.Client, opts webhookcerts.Options, certDir string) error {
	var lastErr error
	err := wait.PollUntilContextTimeout(ctx, webhookCertStartupRetry, webhookCertStartupTimeout, true, func(ctx context.Context) (bool, error) {
		lastErr = ensureWebhookTLS(ctx, c, opts, certDir, false)
		if lastErr != nil {
			klog.InfoS("Waiting to set up the SpokeCluster webhook serving cert", "reason", lastErr.Error())
		}
		return lastErr == nil, nil
	})
	if lastErr != nil {
		return lastErr
	}
	return err
}

// resyncWebhookTLS keeps the serving cert valid until ctx is done. Until
// serving reports that the webhook server is up it checks every startup retry
// interval and leaves the failure policy alone; after it has set the policy it
// checks every resync period.
func resyncWebhookTLS(ctx context.Context, c client.Client, opts webhookcerts.Options, certDir string, serving func() bool) {
	policySet := false
	for {
		period := webhookCertResyncPeriod
		if !policySet {
			period = webhookCertStartupRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(period):
		}
		up := serving()
		if err := ensureWebhookTLS(ctx, c, opts, certDir, up); err != nil {
			klog.ErrorS(err, "Failed to resync the SpokeCluster webhook serving cert")
			continue
		}
		if up && !policySet {
			policySet = true
			klog.InfoS("SpokeCluster webhook server is serving, set the webhook failurePolicy", "failurePolicy", opts.FailurePolicy)
		}
	}
}

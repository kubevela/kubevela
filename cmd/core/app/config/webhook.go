/*
Copyright 2025 The KubeVela Authors.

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
	"fmt"
	"math"
	"time"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	"github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/applicationrevision"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

// WebhookConfig contains webhook configuration.
type WebhookConfig struct {
	UseWebhook  bool
	CertDir     string
	WebhookPort int
	// TLSSecret is the <namespace>/<name> of the Secret that holds the webhook
	// serving cert. If it is set and UseWebhook is true, vela-core creates or
	// renews the cert at startup. vela-core writes the cert to CertDir and sets the caBundle of the
	// webhook configurations.
	TLSSecret string
	// ConfigurationName is the name of the MutatingWebhookConfiguration and the
	// ValidatingWebhookConfiguration whose caBundle vela-core sets. TLSSecret
	// requires it.
	ConfigurationName string
	// FailurePolicy, if not empty, goes to every webhook when the webhook server
	// serves requests.
	FailurePolicy string
	// ConversionCRDs are CRDs whose conversion webhook vela-core points at its
	// webhook Service.
	ConversionCRDs []string
	// ClientCAFile, if set, is a PEM bundle of CAs. The webhook server then
	// requires every caller to present a client cert one of them signed, so
	// only a kube-apiserver configured with an admission kubeconfig holding
	// such a cert reaches the admission handlers, not any pod that can reach
	// the webhook Service.
	ClientCAFile string
	// AdmissionEvalIsolation runs the ComponentDefinition, TraitDefinition and
	// PolicyDefinition webhooks' evaluation of submitted CUE, and the
	// Application webhook's evaluation of an Application whose render cost
	// exceeds the threshold, in a child process first, under
	// AdmissionEvalMemory and AdmissionEvalTimeout.
	AdmissionEvalIsolation bool
	// AdmissionEvalMemory is the child's memory budget.
	AdmissionEvalMemory ByteQuantity
	// AdmissionEvalTimeout is the child's wall-clock budget.
	AdmissionEvalTimeout time.Duration
	// AdmissionEvalApplicationThreshold is the cost of an Application's render
	// (webhookutils.ApplicationRenderCost) above which its admission render
	// runs in the child first.
	AdmissionEvalApplicationThreshold NonNegativeByteQuantity
	// AdmissionRenderBudget is how many bytes of Application parameters
	// admission renders in-process at once; zero derives it from the
	// container's memory and CPU limits.
	AdmissionRenderBudget NonNegativeByteQuantity
}

// NewWebhookConfig creates a new WebhookConfig with defaults.
func NewWebhookConfig() *WebhookConfig {
	return &WebhookConfig{
		UseWebhook:             false,
		CertDir:                "/k8s-webhook-server/serving-certs",
		WebhookPort:            9443,
		AdmissionEvalIsolation: true,
		AdmissionEvalMemory:    ByteQuantity(subproc.DefaultMemoryBudget),
		AdmissionEvalTimeout:   subproc.DefaultTimeout,

		AdmissionEvalApplicationThreshold: NonNegativeByteQuantity(webhookutils.DefaultApplicationEvalThreshold),
	}
}

// AddFlags registers webhook configuration flags.
func (c *WebhookConfig) AddFlags(fs *pflag.FlagSet) {
	fs.BoolVar(&c.UseWebhook, "use-webhook", c.UseWebhook,
		"Enable Admission Webhook")
	fs.StringVar(&c.CertDir, "webhook-cert-dir", c.CertDir,
		"Admission webhook cert/key dir.")
	fs.IntVar(&c.WebhookPort, "webhook-port", c.WebhookPort,
		"admission webhook listen address")
	fs.StringVar(&c.TLSSecret, "webhook-tls-secret", c.TLSSecret,
		"The <namespace>/<name> of the Secret that holds the webhook serving cert. Requires --use-webhook. If you set it, vela-core creates or renews the cert at startup. vela-core writes the cert to --webhook-cert-dir and sets the caBundle of --webhook-configuration. If it is empty (the default), cert-manager or another tool must supply the cert.")
	fs.StringVar(&c.ConfigurationName, "webhook-configuration", c.ConfigurationName,
		"The name of the MutatingWebhookConfiguration and the ValidatingWebhookConfiguration. vela-core sets their caBundle. Use with --webhook-tls-secret.")
	fs.StringVar(&c.FailurePolicy, "webhook-failure-policy", c.FailurePolicy,
		"The failurePolicy (Fail or Ignore) that vela-core sets on every webhook when its webhook server serves requests. Use with --webhook-tls-secret. If it is empty, vela-core does not change the failurePolicy. The AuthenticateApplication feature gate does not go with Ignore.")
	fs.StringSliceVar(&c.ConversionCRDs, "webhook-conversion-crds", c.ConversionCRDs,
		"The CRDs whose conversion webhook vela-core points at its webhook Service. Use with --webhook-tls-secret.")
	fs.StringVar(&c.ClientCAFile, "webhook-client-ca-file", c.ClientCAFile,
		"A PEM file of CAs. If set, the webhook server requires every caller to present a client cert signed by one of them (mutual TLS), so only a kube-apiserver given such a cert in its AdmissionConfiguration kubeconfig can call the admission webhooks. Read at startup. Cannot be used with --webhook-conversion-crds: the API server calls conversion webhooks without a client cert. If it is empty (the default), any caller that can reach the webhook port is served.")
	fs.BoolVar(&c.AdmissionEvalIsolation, "admission-eval-isolation", c.AdmissionEvalIsolation,
		"Evaluate the CUE submitted to the ComponentDefinition, TraitDefinition and PolicyDefinition webhooks, and Applications whose render cost exceeds --admission-eval-application-threshold, in a child process first, under --admission-eval-memory and --admission-eval-timeout, and refuse a request that exceeds them. Turning it off lets one request exhaust vela-core's memory or CPU.")
	fs.Var(&c.AdmissionEvalMemory, "admission-eval-memory",
		"The memory budget for evaluating a submitted template, as a quantity (e.g. 256Mi). The child counts against vela-core's own memory limit.")
	fs.Var((*positiveDuration)(&c.AdmissionEvalTimeout), "admission-eval-timeout",
		"The time budget for evaluating a submitted template (e.g. 5s). It is shortened to fit the admission request's deadline, which the API server sends with each call (the webhook's timeoutSeconds). A request waits for its turn at the child for at most this long and 1s more, and is then refused as busy with a retry message.")
	fs.Var(&c.AdmissionEvalApplicationThreshold, "admission-eval-application-threshold",
		"The cost of an Application's render, in bytes of parameters (component, trait, policy and workflow step properties, plus a tenth of the size of the Application's labels and annotations; with several components or traits, plus a tenth of the components' and metadata's size for each component and trait past the first, as every component's and trait's render carries them), as a quantity (e.g. 64Ki), above which its admission render runs in the child process first. Rendering costs memory and time in proportion to it; below the threshold it runs in-process only. Lower it to bound smaller Applications too, at the cost of a child process and a turn at the Application child slot for each such write; 0 sends every Application with parameters to the child. Raising it lets larger renders run unbounded in-process.")
	fs.Var(&c.AdmissionRenderBudget, "admission-render-budget",
		"How many bytes of Application parameters admission renders in-process at once, as a quantity (e.g. 256Ki); a request waits up to 3s for room and is then refused with a retry message. Each byte holds about 1KiB of memory while it renders. 0 (the default) derives it from the container's limits: a quarter of the memory the evaluation children leave and 4 renders at the threshold per core, whichever is less, and never less than 256Ki.")
	applicationrevision.AddWritersFlag(fs, &applicationrevision.RevisionWriters)
	legacy.Register(fs, "revision-writes", &applicationrevision.LegacyRevisionWrites, legacy.Audit,
		"Lets users other than vela-core and --revision-writers create ApplicationRevisions or change their spec, owner references, labels or annotations. A revision an Application controls, which a pinned Application renders from, is not covered while vela-core's own identity is resolved: whatever this says, only vela-core and --revision-writers may create one or change what it renders from. When vela-core's identity cannot be resolved (it logs a warning at startup), those revisions follow this flag too.")
}

// startSelfTest starts the child self-test. A variable so that tests can see
// it called without spawning.
var startSelfTest = subproc.StartSelfTest

// SyncToAdmissionEvalGlobals applies the admission evaluation settings to
// subproc. It can only turn the guard off: vela-core's main enables it, as only
// that binary serves as its own child. When the guard stays on and the webhook
// is served, it then starts the child self-test.
func (c *WebhookConfig) SyncToAdmissionEvalGlobals() {
	if !c.AdmissionEvalIsolation {
		subproc.SetEnabled(false)
	}
	subproc.SetDefaultLimits(subproc.Limits{Memory: c.AdmissionEvalMemory.Value(), Timeout: c.AdmissionEvalTimeout})
	webhookutils.SetApplicationEvalThreshold(int(c.AdmissionEvalApplicationThreshold.Value()))
	// After the limits above, which a derived budget reads.
	webhookutils.SetApplicationRenderBudget(c.AdmissionRenderBudget.Value())
	if c.UseWebhook && subproc.Enabled() {
		startSelfTest()
	}
}

// ByteQuantity is a byte count given on the command line as a Kubernetes
// quantity, e.g. 256Mi. It must be positive, and fit an int64.
type ByteQuantity int64

// maxByteQuantity is the largest byte count the quantity flags hold.
var maxByteQuantity = resource.NewQuantity(math.MaxInt64, resource.DecimalSI)

// parseByteQuantity parses s as a quantity of bytes, refusing one past an int64:
// Quantity.Value would wrap it (9223372036854775808 reads as a negative count,
// 99999999999999999999999 as about 2e17) or read a huge exponent as 0. (ParseQuantity
// itself clamps a binary suffix that overflows, such as 8Ei, to the int64 maximum.)
func parseByteQuantity(s string) (int64, error) {
	v, err := resource.ParseQuantity(s)
	if err != nil {
		return 0, err
	}
	if v.Cmp(*maxByteQuantity) > 0 {
		return 0, fmt.Errorf("must be at most %d bytes, got %s", int64(math.MaxInt64), s)
	}
	return v.Value(), nil
}

// Value returns the byte count.
func (q *ByteQuantity) Value() int64 { return int64(*q) }

// String implements pflag.Value.
func (q *ByteQuantity) String() string {
	return resource.NewQuantity(int64(*q), resource.BinarySI).String()
}

// Set implements pflag.Value.
func (q *ByteQuantity) Set(s string) error {
	v, err := parseByteQuantity(s)
	if err != nil {
		return err
	}
	if v <= 0 {
		return fmt.Errorf("must be positive, got %s", s)
	}
	*q = ByteQuantity(v)
	return nil
}

// Type implements pflag.Value.
func (q *ByteQuantity) Type() string { return "quantity" }

// NonNegativeByteQuantity is a byte count given on the command line as a
// Kubernetes quantity, e.g. 64Ki. It may be zero.
type NonNegativeByteQuantity int64

// Value returns the byte count.
func (q *NonNegativeByteQuantity) Value() int64 { return int64(*q) }

// String implements pflag.Value.
func (q *NonNegativeByteQuantity) String() string {
	return resource.NewQuantity(int64(*q), resource.BinarySI).String()
}

// Set implements pflag.Value.
func (q *NonNegativeByteQuantity) Set(s string) error {
	v, err := parseByteQuantity(s)
	if err != nil {
		return err
	}
	if v < 0 {
		return fmt.Errorf("must not be negative, got %s", s)
	}
	*q = NonNegativeByteQuantity(v)
	return nil
}

// Type implements pflag.Value.
func (q *NonNegativeByteQuantity) Type() string { return "quantity" }

// positiveDuration is a time.Duration flag that must be positive.
type positiveDuration time.Duration

func (d *positiveDuration) String() string { return time.Duration(*d).String() }

func (d *positiveDuration) Set(s string) error {
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	if v <= 0 {
		return fmt.Errorf("must be positive, got %s", s)
	}
	*d = positiveDuration(v)
	return nil
}

func (d *positiveDuration) Type() string { return "duration" }

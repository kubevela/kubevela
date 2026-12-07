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

// Package webhookguard keeps the webhook that stamps the identity of Applications registered
// for them. With AuthenticateApplication on the controller acts as the identity an Application's
// annotations name, and those are the requester's only for the writes the mutating webhook
// sees. A registration that is edited so that the webhook misses Applications is repaired, and
// while it cannot be, the stored identities are not taken as stamped.
package webhookguard

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ApplicationWebhookName is the entry of the MutatingWebhookConfiguration that sends
	// Applications to the handler which stamps their identity.
	ApplicationWebhookName = "mutating.core.oam.dev.v1beta1.applications"
	// ApplicationWebhookPath is where the webhook server serves that handler.
	ApplicationWebhookPath = "/mutating-core-oam-dev-v1beta1-applications"

	// resyncPeriod is how often the registration is read when no change is reported.
	resyncPeriod = 30 * time.Second
	// rewatchDelay is how long to wait before watching again after a watch ended.
	rewatchDelay = 2 * time.Second
	// checkTimeout bounds one read of the registration and the write that puts it back.
	checkTimeout = 15 * time.Second
	// restoreAttempts is how often putting the registration back is tried when someone else
	// writes it at the same moment.
	restoreAttempts = 3
	// readGrace is how long the registration may go unread before the identities stop being
	// taken as stamped: a read that fails once is no sign of a change, one that keeps failing
	// leaves the registration unwatched.
	readGrace = time.Minute
	// restoreLimit is how often the registration is put back within restoreWindow. Something
	// that undoes it more often than that is left to win until the window has passed, and the
	// identities are not taken as stamped meanwhile.
	restoreLimit  = 5
	restoreWindow = time.Minute
)

// Guard watches one MutatingWebhookConfiguration for its Application entry.
type Guard struct {
	client client.WithWatch
	name   string
	// namespace is where the webhook Service is: the namespace vela-core runs in.
	namespace string
	now       func() time.Time

	enforcing atomic.Bool

	mu sync.Mutex
	// known is the Application entry as last seen sending every Application to the webhook.
	// It is what a removed entry is put back from.
	known *admissionregistrationv1.MutatingWebhook
	// restored are the times the registration was put back within restoreWindow.
	restored []time.Time
	// read is when the registration was last read.
	read time.Time
	// reported is whether the state has been logged once.
	reported bool
}

// New returns a Guard of the MutatingWebhookConfiguration called name, read and written through
// c, which must not depend on a cache that is not started. The webhook Service is expected in
// namespace. Until Check has seen the webhook registered for Applications, Enforcing is false.
func New(c client.WithWatch, name, namespace string) *Guard {
	return &Guard{client: c, name: name, namespace: namespace, now: time.Now}
}

// Enforcing reports whether the webhook is registered for every Application, as far as the
// Guard last saw, so that the identities stored on Applications can be taken as stamped.
func (g *Guard) Enforcing() bool {
	return g.enforcing.Load()
}

// NeedLeaderElection is false: every replica reads Application identities, a standby in its
// webhook and a worker shard in its controller.
func (g *Guard) NeedLeaderElection() bool { return false }

// Start checks the registration on every change to it and every resyncPeriod, until ctx ends.
func (g *Guard) Start(ctx context.Context) error {
	for ctx.Err() == nil {
		g.watch(ctx)
		select {
		case <-ctx.Done():
		case <-time.After(rewatchDelay):
		}
	}
	return nil
}

// watch checks the registration for as long as one watch on it lasts. It watches first and
// checks after, so a change made in between is not missed.
func (g *Guard) watch(ctx context.Context) {
	watcher, err := g.client.Watch(ctx, &admissionregistrationv1.MutatingWebhookConfigurationList{})
	if err != nil {
		klog.ErrorS(err, "Failed to watch the webhook registration", "configuration", g.name)
		g.Check(ctx)
		return
	}
	defer watcher.Stop()
	g.Check(ctx)
	resync := time.NewTicker(resyncPeriod)
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-resync.C:
			g.Check(ctx)
		case event, open := <-watcher.ResultChan():
			if !open {
				return
			}
			if configuration, ok := event.Object.(*admissionregistrationv1.MutatingWebhookConfiguration); ok && configuration.Name == g.name {
				g.Check(ctx)
			}
		}
	}
}

// Check reads the registration once. If the webhook is registered for every Application, that
// is remembered. If not, the entry is repaired: what makes the webhook miss Applications is
// taken out, and a removed entry is put back as it was last seen. Enforcing is false for as
// long as that fails. A registration that cannot be read leaves Enforcing as it was for
// readGrace, unless vela-core is not allowed to read it.
func (g *Guard) Check(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	for attempt := 0; attempt < restoreAttempts; attempt++ {
		configuration := &admissionregistrationv1.MutatingWebhookConfiguration{}
		err := g.client.Get(ctx, client.ObjectKey{Name: g.name}, configuration)
		switch {
		case apierrors.IsNotFound(err):
			g.set(false, "the MutatingWebhookConfiguration does not exist, and vela-core may not create one")
			return
		case apierrors.IsForbidden(err):
			g.set(false, "vela-core is not allowed to read the MutatingWebhookConfiguration")
			return
		case err != nil:
			klog.ErrorS(err, "Failed to read the webhook registration", "configuration", g.name)
			if g.now().Sub(g.read) > readGrace {
				g.set(false, "the MutatingWebhookConfiguration could not be read for more than "+readGrace.String())
			}
			return
		}
		g.read = g.now()
		at := slices.IndexFunc(configuration.Webhooks, func(hook admissionregistrationv1.MutatingWebhook) bool {
			return hook.Name == ApplicationWebhookName
		})
		if at >= 0 && len(g.misses(&configuration.Webhooks[at])) == 0 {
			g.known = configuration.Webhooks[at].DeepCopy()
			g.set(true, "")
			return
		}
		var why []string
		switch {
		case at >= 0:
			why = g.misses(&configuration.Webhooks[at])
			if !g.repair(&configuration.Webhooks[at]) {
				g.set(false, "the webhook misses Applications ("+strings.Join(why, ", ")+"), and vela-core has not seen where it is served")
				return
			}
		case g.known != nil:
			why = []string{"the entry is removed"}
			configuration.Webhooks = append(configuration.Webhooks, *g.known.DeepCopy())
		default:
			g.set(false, "the webhook has not been seen registered for Applications")
			return
		}
		if !g.mayRestore() {
			g.set(false, "the webhook misses Applications ("+strings.Join(why, ", ")+"), and something keeps undoing the repair")
			return
		}
		err = g.client.Update(ctx, configuration)
		switch {
		case err == nil:
			g.restored = append(g.restored, g.now())
			klog.InfoS("The webhook registration was changed so that the webhook missed Applications; repaired it. "+
				"Applications written meanwhile were not stamped with their author",
				"configuration", g.name, "webhook", ApplicationWebhookName, "change", strings.Join(why, ", "))
			continue // read it back: the repair counts only once it is seen in place
		case apierrors.IsConflict(err):
			continue
		default:
			klog.ErrorS(err, "Failed to repair the webhook registration", "configuration", g.name)
			g.set(false, "the webhook misses Applications ("+strings.Join(why, ", ")+"), and its registration could not be repaired")
			return
		}
	}
	g.set(false, "the webhook misses Applications, and its registration keeps being written by something else")
}

// misses lists what, in an entry, lets Applications past the webhook unstamped. An empty list
// means every create and update of an Application is sent to vela-core's webhook.
func (g *Guard) misses(hook *admissionregistrationv1.MutatingWebhook) []string {
	var why []string
	if !coversApplications(hook.Rules) {
		why = append(why, "its rules do not cover creating and updating Applications")
	}
	if selects(hook.NamespaceSelector) {
		why = append(why, "it has a namespace selector")
	}
	if selects(hook.ObjectSelector) {
		why = append(why, "it has an object selector")
	}
	if len(hook.MatchConditions) > 0 {
		why = append(why, "it has match conditions")
	}
	if !g.served(hook.ClientConfig) {
		why = append(why, "it is not sent to the webhook of vela-core")
	}
	// On Ignore an Application the webhook cannot be asked about is admitted as its author
	// wrote it.
	if hook.FailurePolicy == nil || *hook.FailurePolicy != admissionregistrationv1.Fail {
		why = append(why, "its failure policy is not Fail")
	}
	return why
}

// selects reports whether a selector leaves anything out.
func selects(selector *metav1.LabelSelector) bool {
	return selector != nil && (len(selector.MatchLabels) > 0 || len(selector.MatchExpressions) > 0)
}

// served reports whether a client configuration calls the handler that stamps identities, on a
// Service in the namespace vela-core runs in.
func (g *Guard) served(config admissionregistrationv1.WebhookClientConfig) bool {
	return config.URL == nil && config.Service != nil && config.Service.Namespace == g.namespace &&
		config.Service.Path != nil && *config.Service.Path == ApplicationWebhookPath
}

// repair takes out of an entry what makes the webhook miss Applications, and reports whether
// it could. The rules, the selectors, the match conditions and the failure policy have one
// right value. Where the entry is sent has not: that is taken from the entry last seen, and
// without one there is nothing to send it to. The CA bundle and the rest stay as they are:
// vela-core and the chart keep those up to date.
func (g *Guard) repair(hook *admissionregistrationv1.MutatingWebhook) bool {
	if !g.served(hook.ClientConfig) {
		if g.known == nil {
			return false
		}
		hook.ClientConfig.URL = nil
		hook.ClientConfig.Service = g.known.ClientConfig.Service.DeepCopy()
	}
	if !coversApplications(hook.Rules) {
		hook.Rules = []admissionregistrationv1.RuleWithOperations{{
			Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
			Rule: admissionregistrationv1.Rule{APIGroups: []string{"core.oam.dev"}, APIVersions: []string{"v1beta1"},
				Resources: []string{"applications"}},
		}}
	}
	hook.NamespaceSelector, hook.ObjectSelector, hook.MatchConditions = nil, nil, nil
	hook.FailurePolicy = ptr.To(admissionregistrationv1.Fail)
	return true
}

// mayRestore reports whether the registration may be put back once more: not when it was put
// back restoreLimit times within restoreWindow already.
func (g *Guard) mayRestore() bool {
	since := g.now().Add(-restoreWindow)
	g.restored = slices.DeleteFunc(g.restored, func(at time.Time) bool { return at.Before(since) })
	return len(g.restored) < restoreLimit
}

// coversApplications reports whether rules send both the create and the update of every
// Application to the webhook.
func coversApplications(rules []admissionregistrationv1.RuleWithOperations) bool {
	creates, updates := false, false
	for _, rule := range rules {
		if !names(rule.APIGroups, "core.oam.dev") || !names(rule.APIVersions, "v1beta1") || !names(rule.Resources, "applications") {
			continue
		}
		if rule.Scope != nil && *rule.Scope != admissionregistrationv1.AllScopes && *rule.Scope != admissionregistrationv1.NamespacedScope {
			continue
		}
		all := slices.Contains(rule.Operations, admissionregistrationv1.OperationAll)
		creates = creates || all || slices.Contains(rule.Operations, admissionregistrationv1.Create)
		updates = updates || all || slices.Contains(rule.Operations, admissionregistrationv1.Update)
	}
	return creates && updates
}

func names(values []string, value string) bool {
	return slices.Contains(values, value) || slices.Contains(values, "*")
}

// set records whether the webhook is registered for Applications, and logs it the first time
// and whenever it changes.
func (g *Guard) set(enforcing bool, reason string) {
	if g.enforcing.Swap(enforcing) == enforcing && g.reported {
		return
	}
	g.reported = true
	if enforcing {
		klog.InfoS("The webhook that stamps the identity of Applications is registered for them", "configuration", g.name)
		return
	}
	klog.ErrorS(nil, "The webhook that stamps the identity of Applications is not registered for them: "+
		"Applications run as the default user until it is", "configuration", g.name, "reason", reason)
}

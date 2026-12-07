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
// sees. A registration that is edited so that the webhook misses Applications is put back, and
// while it cannot be, the stored identities are not taken as stamped.
package webhookguard

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ApplicationWebhookName is the entry of the MutatingWebhookConfiguration that sends
	// Applications to the handler which stamps their identity.
	ApplicationWebhookName = "mutating.core.oam.dev.v1beta1.applications"

	// resyncPeriod is how often the registration is read when no change is reported.
	resyncPeriod = 30 * time.Second
	// rewatchDelay is how long to wait before watching again after a watch ended.
	rewatchDelay = 2 * time.Second
	// restoreAttempts is how often putting the registration back is tried when someone else
	// writes it at the same moment.
	restoreAttempts = 3
)

// Guard watches one MutatingWebhookConfiguration for its Application entry.
type Guard struct {
	client client.WithWatch
	name   string

	enforcing atomic.Bool

	mu sync.Mutex
	// known is the Application entry as last seen sending every Application to the webhook.
	known *admissionregistrationv1.MutatingWebhook
	// reported is whether the state has been logged once.
	reported bool
}

// New returns a Guard of the MutatingWebhookConfiguration called name, read and written through
// c, which must not depend on a cache that is not started. Until Check has seen the webhook
// registered for Applications, Enforcing is false.
func New(c client.WithWatch, name string) *Guard {
	return &Guard{client: c, name: name}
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
// is remembered. If a change made it miss Applications, the entry is put back as it was last
// seen, and Enforcing is false for as long as that fails. A registration that cannot be read
// leaves Enforcing as it was.
func (g *Guard) Check(ctx context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for attempt := 0; attempt < restoreAttempts; attempt++ {
		configuration := &admissionregistrationv1.MutatingWebhookConfiguration{}
		err := g.client.Get(ctx, client.ObjectKey{Name: g.name}, configuration)
		switch {
		case apierrors.IsNotFound(err):
			g.set(false, "the MutatingWebhookConfiguration does not exist, and vela-core may not create one")
			return
		case err != nil:
			klog.ErrorS(err, "Failed to read the webhook registration", "configuration", g.name)
			return
		}
		at := slices.IndexFunc(configuration.Webhooks, func(hook admissionregistrationv1.MutatingWebhook) bool {
			return hook.Name == ApplicationWebhookName
		})
		if at >= 0 && !g.misses(&configuration.Webhooks[at]) {
			g.known = configuration.Webhooks[at].DeepCopy()
			g.set(true, "")
			return
		}
		if g.known == nil {
			g.set(false, "the webhook has not been seen registered for Applications")
			return
		}
		if at < 0 {
			configuration.Webhooks = append(configuration.Webhooks, *g.known.DeepCopy())
		} else {
			g.restore(&configuration.Webhooks[at])
		}
		err = g.client.Update(ctx, configuration)
		switch {
		case err == nil:
			klog.InfoS("The webhook registration was changed so that the webhook missed Applications; put it back. "+
				"Applications written meanwhile were not stamped with their author",
				"configuration", g.name, "webhook", ApplicationWebhookName)
			g.set(true, "")
			return
		case apierrors.IsConflict(err):
			continue
		default:
			klog.ErrorS(err, "Failed to put the webhook registration back", "configuration", g.name)
			g.set(false, "the webhook misses Applications and its registration could not be put back")
			return
		}
	}
	g.set(false, "the webhook misses Applications and its registration keeps being written by something else")
}

// misses reports whether an entry lets Applications past the webhook: its rules do not cover
// creating and updating them, or, compared with the entry last seen, it selects fewer of them
// or sends them somewhere else.
func (g *Guard) misses(hook *admissionregistrationv1.MutatingWebhook) bool {
	if !coversApplications(hook.Rules) {
		return true
	}
	if g.known == nil {
		return false
	}
	return narrower(hook.NamespaceSelector, g.known.NamespaceSelector) ||
		narrower(hook.ObjectSelector, g.known.ObjectSelector) ||
		(len(hook.MatchConditions) > 0 && !apiequality.Semantic.DeepEqual(hook.MatchConditions, g.known.MatchConditions)) ||
		!apiequality.Semantic.DeepEqual(hook.ClientConfig.Service, g.known.ClientConfig.Service) ||
		!apiequality.Semantic.DeepEqual(hook.ClientConfig.URL, g.known.ClientConfig.URL)
}

// narrower reports whether a selector may select less than the one known: it selects
// something, and is not the known one.
func narrower(selector, known *metav1.LabelSelector) bool {
	if selector == nil || (len(selector.MatchLabels) == 0 && len(selector.MatchExpressions) == 0) {
		return false
	}
	return !apiequality.Semantic.DeepEqual(selector, known)
}

// restore sets, on an entry, everything that decides which Applications reach the webhook and
// where they are sent to what the entry last seen had. The rest, such as the CA bundle and the
// failure policy, stays: vela-core and the chart keep those up to date.
func (g *Guard) restore(hook *admissionregistrationv1.MutatingWebhook) {
	known := g.known.DeepCopy()
	hook.Rules = known.Rules
	hook.NamespaceSelector = known.NamespaceSelector
	hook.ObjectSelector = known.ObjectSelector
	hook.MatchConditions = known.MatchConditions
	hook.ClientConfig.Service = known.ClientConfig.Service
	hook.ClientConfig.URL = known.ClientConfig.URL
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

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
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

const (
	networkPolicyTemplate = "vela-core/templates/admission-webhooks/networkPolicy.yaml"
	controllerTemplate    = "vela-core/templates/kubevela-controller.yaml"
)

// renderAdmissionWebhooks renders the chart, as helm template does, with admissionWebhooks
// values merged over the defaults, for a cluster recent enough for the NetworkPolicy.
func renderAdmissionWebhooks(t *testing.T, admissionWebhooks map[string]interface{}) (map[string]string, error) {
	t.Helper()
	return renderAdmissionWebhooksOn(t, "v1.30.0", admissionWebhooks)
}

// capabilitiesOf is the default capabilities on a cluster of kubeVersion.
func capabilitiesOf(kubeVersion string) *chartutil.Capabilities {
	caps := *chartutil.DefaultCapabilities
	v := strings.Split(strings.TrimPrefix(kubeVersion, "v"), ".")
	caps.KubeVersion = chartutil.KubeVersion{Version: kubeVersion, Major: v[0], Minor: v[1]}
	return &caps
}

func renderAdmissionWebhooksOn(t *testing.T, kubeVersion string, admissionWebhooks map[string]interface{}) (map[string]string, error) {
	t.Helper()
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	overrides := map[string]interface{}{}
	if admissionWebhooks != nil {
		overrides["admissionWebhooks"] = admissionWebhooks
	}
	vals, err := chartutil.ToRenderValues(chart, overrides,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, capabilitiesOf(kubeVersion))
	require.NoError(t, err)
	return engine.Render(chart, vals)
}

func controllerDeployment(t *testing.T, out map[string]string) *appsv1.Deployment {
	t.Helper()
	for _, doc := range strings.Split(out[controllerTemplate], "\n---") {
		if !strings.Contains(doc, "kind: Deployment") {
			continue
		}
		d := &appsv1.Deployment{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), d))
		return d
	}
	t.Fatal("no Deployment rendered")
	return nil
}

// Off by default: no NetworkPolicy, no client CA flag, so existing installs are unchanged.
func TestChartWebhookAccessControlsAreOffByDefault(t *testing.T) {
	out, err := renderAdmissionWebhooks(t, nil)
	require.NoError(t, err)
	require.Empty(t, strings.TrimSpace(out[networkPolicyTemplate]))
	d := controllerDeployment(t, out)
	require.NotContains(t, strings.Join(d.Spec.Template.Spec.Containers[0].Args, " "), "--webhook-client-ca-file")
	for _, v := range d.Spec.Template.Spec.Volumes {
		require.NotEqual(t, "webhook-client-ca", v.Name)
	}
}

// networkPolicy.enabled admits only the configured peers to the webhook port and leaves every
// other port of vela-core open as before (metrics, health probes, the cluster gateway).
func TestChartWebhookNetworkPolicy(t *testing.T) {
	from := []interface{}{map[string]interface{}{"ipBlock": map[string]interface{}{"cidr": "10.0.0.0/24"}}}
	out, err := renderAdmissionWebhooks(t, map[string]interface{}{"networkPolicy": map[string]interface{}{"enabled": true, "from": from}})
	require.NoError(t, err)
	np := &networkingv1.NetworkPolicy{}
	require.NoError(t, yaml.Unmarshal([]byte(out[networkPolicyTemplate]), np))
	require.Equal(t, "NetworkPolicy", np.Kind)
	require.Equal(t, "vela-system", np.Namespace)
	require.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}, np.Spec.PolicyTypes)
	require.Equal(t, controllerDeployment(t, out).Spec.Selector.MatchLabels, np.Spec.PodSelector.MatchLabels)
	require.Len(t, np.Spec.Ingress, 2)

	webhook := np.Spec.Ingress[0]
	require.Len(t, webhook.Ports, 1)
	require.Equal(t, 9443, webhook.Ports[0].Port.IntValue())
	require.Nil(t, webhook.Ports[0].EndPort)
	require.Len(t, webhook.From, 1)
	require.Equal(t, "10.0.0.0/24", webhook.From[0].IPBlock.CIDR)

	rest := np.Spec.Ingress[1]
	require.Empty(t, rest.From, "every other port stays open to all")
	require.Len(t, rest.Ports, 2)
	require.Equal(t, 1, rest.Ports[0].Port.IntValue())
	require.EqualValues(t, 9442, *rest.Ports[0].EndPort)
	require.Equal(t, 9444, rest.Ports[1].Port.IntValue())
	require.EqualValues(t, 65535, *rest.Ports[1].EndPort)

	// Enabled with no peer would shut the API server out of every admission call.
	_, err = renderAdmissionWebhooks(t, map[string]interface{}{"networkPolicy": map[string]interface{}{"enabled": true}})
	require.ErrorContains(t, err, "admissionWebhooks.networkPolicy.from")
}

// clientAuth.enabled mounts the CA Secret and passes --webhook-client-ca-file; the chart refuses
// it without a Secret, and together with appConversion, whose conversion calls the API server
// makes without a client cert.
func TestChartWebhookClientAuth(t *testing.T) {
	out, err := renderAdmissionWebhooks(t, map[string]interface{}{"clientAuth": map[string]interface{}{"enabled": true, "caSecretName": "apiserver-webhook-client-ca"}})
	require.NoError(t, err)
	d := controllerDeployment(t, out)
	c := d.Spec.Template.Spec.Containers[0]
	require.Contains(t, c.Args, "--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt")
	var mounted bool
	for _, m := range c.VolumeMounts {
		if m.Name == "webhook-client-ca" {
			mounted = m.MountPath == "/etc/k8s-webhook-client-ca" && m.ReadOnly
		}
	}
	require.True(t, mounted, "the CA is mounted read-only")
	var fromSecret string
	for _, v := range d.Spec.Template.Spec.Volumes {
		if v.Name == "webhook-client-ca" && v.Secret != nil {
			fromSecret = v.Secret.SecretName
		}
	}
	require.Equal(t, "apiserver-webhook-client-ca", fromSecret)

	_, err = renderAdmissionWebhooks(t, map[string]interface{}{"clientAuth": map[string]interface{}{"enabled": true}})
	require.ErrorContains(t, err, "admissionWebhooks.clientAuth.caSecretName")
	_, err = renderAdmissionWebhooks(t, map[string]interface{}{
		"clientAuth":    map[string]interface{}{"enabled": true, "caSecretName": "ca"},
		"appConversion": map[string]interface{}{"enabled": true},
	})
	require.ErrorContains(t, err, "admissionWebhooks.appConversion")
}

// A release whose values predate clientAuth and networkPolicy upgrades with --reuse-values with
// both off, instead of failing to render on a nil map.
func TestChartWebhookAccessControlsOffWhenValuesPredateThem(t *testing.T) {
	out, err := renderControllerWithout(t, nil, "admissionWebhooks.clientAuth", "admissionWebhooks.networkPolicy")
	require.NoError(t, err)
	require.Empty(t, strings.TrimSpace(out[networkPolicyTemplate]))
	d := controllerDeployment(t, out)
	require.NotContains(t, strings.Join(d.Spec.Template.Spec.Containers[0].Args, " "), "--webhook-client-ca-file")
	require.Contains(t, d.Spec.Template.Spec.Containers[0].Args, "--use-webhook=true")
	for _, v := range d.Spec.Template.Spec.Volumes {
		require.NotEqual(t, "webhook-client-ca", v.Name)
	}
}

// Turning clientAuth on adds exactly the flag, the mount and the volume, and turning it off
// leaves no trace: the off render is the on render less those lines, so the default render is
// byte for byte what it was before clientAuth existed.
func TestChartWebhookClientAuthAddsOnlyItsLines(t *testing.T) {
	off, err := renderAdmissionWebhooks(t, nil)
	require.NoError(t, err)
	on, err := renderAdmissionWebhooks(t, map[string]interface{}{"clientAuth": map[string]interface{}{"enabled": true, "caSecretName": "apiserver-webhook-client-ca"}})
	require.NoError(t, err)
	got := on[controllerTemplate]
	for _, block := range []string{
		"            - \"--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt\"\n",
		"            - mountPath: /etc/k8s-webhook-client-ca\n" +
			"              name: webhook-client-ca\n" +
			"              readOnly: true\n",
		"        - name: webhook-client-ca\n" +
			"          secret:\n" +
			"            defaultMode: 420\n" +
			"            secretName: apiserver-webhook-client-ca\n",
	} {
		require.Equal(t, 1, strings.Count(got, block), block)
		got = strings.Replace(got, block, "", 1)
	}
	require.Equal(t, off[controllerTemplate], got)
}

// The NetworkPolicy's second rule has no empty range at either end of the port space.
func TestChartWebhookNetworkPolicyAtTheEdgesOfThePortRange(t *testing.T) {
	from := []interface{}{map[string]interface{}{"ipBlock": map[string]interface{}{"cidr": "10.0.0.0/24"}}}
	render := func(port int) *networkingv1.NetworkPolicy {
		chart, err := loader.Load("../../../charts/vela-core")
		require.NoError(t, err)
		vals, err := chartutil.ToRenderValues(chart, map[string]interface{}{
			"webhookService":    map[string]interface{}{"port": port},
			"admissionWebhooks": map[string]interface{}{"networkPolicy": map[string]interface{}{"enabled": true, "from": from}},
		}, chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, capabilitiesOf("v1.30.0"))
		require.NoError(t, err)
		out, err := engine.Render(chart, vals)
		require.NoError(t, err)
		np := &networkingv1.NetworkPolicy{}
		require.NoError(t, yaml.Unmarshal([]byte(out[networkPolicyTemplate]), np))
		return np
	}

	np := render(1)
	require.Equal(t, 1, np.Spec.Ingress[0].Ports[0].Port.IntValue())
	require.Len(t, np.Spec.Ingress[1].Ports, 1)
	require.Equal(t, 2, np.Spec.Ingress[1].Ports[0].Port.IntValue())
	require.EqualValues(t, 65535, *np.Spec.Ingress[1].Ports[0].EndPort)

	np = render(65535)
	require.Equal(t, 65535, np.Spec.Ingress[0].Ports[0].Port.IntValue())
	require.Len(t, np.Spec.Ingress[1].Ports, 1)
	require.Equal(t, 1, np.Spec.Ingress[1].Ports[0].Port.IntValue())
	require.EqualValues(t, 65534, *np.Spec.Ingress[1].Ports[0].EndPort)
}

// The NetworkPolicy's port ranges (endPort) need Kubernetes 1.25: an older API server keeps only
// the first port of each range and cuts off the probes and metrics, so the chart refuses it there.
func TestChartWebhookNetworkPolicyNeedsKubernetes125(t *testing.T) {
	values := map[string]interface{}{"networkPolicy": map[string]interface{}{"enabled": true,
		"from": []interface{}{map[string]interface{}{"ipBlock": map[string]interface{}{"cidr": "10.0.0.0/24"}}}}}
	_, err := renderAdmissionWebhooksOn(t, "v1.24.9", values)
	require.ErrorContains(t, err, "Kubernetes 1.25")
	out, err := renderAdmissionWebhooksOn(t, "v1.25.0", values)
	require.NoError(t, err)
	require.Contains(t, out[networkPolicyTemplate], "kind: NetworkPolicy")
	out, err = renderAdmissionWebhooksOn(t, "v1.25.3-gke.100", values)
	require.NoError(t, err)
	require.Contains(t, out[networkPolicyTemplate], "kind: NetworkPolicy")
	// Off, an old cluster renders as before.
	_, err = renderAdmissionWebhooksOn(t, "v1.24.9", nil)
	require.NoError(t, err)
}

// An empty or missing caSecretKey (a release upgraded with --reuse-values from one without the
// clientAuth block) reads the CA from ca.crt, not from the mount directory.
func TestChartWebhookClientAuthDefaultsTheCAKey(t *testing.T) {
	for name, clientAuth := range map[string]map[string]interface{}{
		"empty": {"enabled": true, "caSecretName": "ca", "caSecretKey": ""},
		"null":  {"enabled": true, "caSecretName": "ca", "caSecretKey": nil},
	} {
		out, err := renderAdmissionWebhooks(t, map[string]interface{}{"clientAuth": clientAuth})
		require.NoError(t, err, name)
		require.Contains(t, controllerDeployment(t, out).Spec.Template.Spec.Containers[0].Args,
			"--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt", name)
	}
	out, err := renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"clientAuth": map[string]interface{}{"enabled": true, "caSecretName": "ca"}}}, "admissionWebhooks.clientAuth")
	require.NoError(t, err)
	require.Contains(t, controllerDeployment(t, out).Spec.Template.Spec.Containers[0].Args,
		"--webhook-client-ca-file=/etc/k8s-webhook-client-ca/ca.crt")
}

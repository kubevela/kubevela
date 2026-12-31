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

package multicluster

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

const (
	// DispatchServiceAccount is the ServiceAccount the hub reaches a dispatch-only cluster as.
	DispatchServiceAccount = "vela-dispatch"
	// LabelDispatchOnly marks the hub's credential for a cluster joined with --dispatch-only.
	LabelDispatchOnly = "cluster.core.oam.dev/dispatch-only"
	// AnnotationAgentStatusKey records, on the hub's credential for a cluster joined
	// --dispatch-only, the public key its vela-agent signs Component statuses with: <ID>:<base64>.
	AnnotationAgentStatusKey = "cluster.core.oam.dev/agent-status-key"

	// agentStatusKey is componentdispatch.AgentKeyConfigMap.
	agentStatusKey = "vela-agent-status-key"

	dispatchTokenSecret = DispatchServiceAccount + "-token"
	// dispatchTrustSecret is the trust Secret the hub keeps pushed (componentdispatch.TrustSecret);
	// named here because componentdispatch imports this package.
	dispatchTrustSecret = "vela-component-trust"
	// dispatchTrustRoot is componentdispatch.TrustRootConfigMap.
	dispatchTrustRoot     = "vela-component-trust-root"
	dispatchPayloadSuffix = "-payload"
)

// DispatchUsername is the identity the hub writes to a dispatch-only cluster as. vela-agent there
// must list it in --component-producers.
func DispatchUsername() string {
	return "system:serviceaccount:" + types.DefaultKubeVelaNS + ":" + DispatchServiceAccount
}

// dispatchValidations hold the dispatch credential to Components outside vela-system, Opaque
// payload Secrets (named <Component>-payload and labelled with their cluster, before and after a
// write), and the trust Secret in vela-system. RBAC cannot tell one Secret from another, and a
// service-account-token Secret this identity could create and read back would carry any
// ServiceAccount's rights.
var dispatchValidations = []admissionregistrationv1.Validation{{
	Expression: "request.resource.resource != 'components' || request.namespace != '" + types.DefaultKubeVelaNS + "'",
	Message:    "the dispatch credential writes no Component in " + types.DefaultKubeVelaNS,
}, {
	Expression: "request.resource.resource != 'secrets' || request.namespace != '" + types.DefaultKubeVelaNS + "' || variables.secret.metadata.name == '" + dispatchTrustSecret + "'",
	Message:    "the dispatch credential writes no Secret in " + types.DefaultKubeVelaNS + " but the trust Secret",
}, {
	Expression: "request.resource.resource != 'secrets' || request.namespace == '" + types.DefaultKubeVelaNS + "' || (variables.isPayload && (request.operation != 'UPDATE' || variables.wasPayload))",
	Message:    "the dispatch credential writes only payload Secrets: Opaque, named <Component>-payload and labelled with their cluster",
}}

// ProvisionDispatchCredential sets up, on the cluster cli writes to, a ServiceAccount that may
// write Components and their payload Secrets and nothing else, held to that by RBAC and a
// ValidatingAdmissionPolicy, and returns its token. The token is a long-lived ServiceAccount
// token Secret: it is not rotated.
func ProvisionDispatchCredential(ctx context.Context, cli client.Client, timeout time.Duration) ([]byte, error) {
	ns := types.DefaultKubeVelaNS
	labels := map[string]string{"app.kubernetes.io/managed-by": "vela-cluster-join"}
	verbs := []string{"get", "list", "watch", "create", "update", "patch", "delete"}
	rules := []rbacv1.PolicyRule{
		{APIGroups: []string{"core.oam.dev"}, Resources: []string{"components"}, Verbs: verbs},
		{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: verbs},
	}
	subject := rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: DispatchServiceAccount, Namespace: ns}
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: DispatchServiceAccount}}
	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: DispatchServiceAccount}}
	objects := []struct {
		obj    client.Object
		mutate func()
	}{
		{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, func() {}},
		{&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: DispatchServiceAccount, Namespace: ns}}, func() {}},
		{&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: DispatchServiceAccount}}, nil},
		{&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: DispatchServiceAccount}}, nil},
		{policy, func() {
			policy.Spec = admissionregistrationv1.ValidatingAdmissionPolicySpec{
				FailurePolicy: ptr.To(admissionregistrationv1.Fail),
				MatchConstraints: &admissionregistrationv1.MatchResources{ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
					RuleWithOperations: admissionregistrationv1.RuleWithOperations{
						Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update, admissionregistrationv1.Delete},
						Rule:       admissionregistrationv1.Rule{APIGroups: []string{"", "core.oam.dev"}, APIVersions: []string{"*"}, Resources: []string{"secrets", "components"}},
					},
				}}},
				MatchConditions: []admissionregistrationv1.MatchCondition{{
					Name: "dispatch-credential", Expression: fmt.Sprintf("request.userInfo.username == %q", DispatchUsername()),
				}},
				Variables: []admissionregistrationv1.Variable{
					{Name: "secret", Expression: "request.operation == 'DELETE' ? oldObject : object"},
					{Name: "isPayload", Expression: payloadExpression("variables.secret")},
					{Name: "wasPayload", Expression: "request.operation == 'UPDATE' && " + payloadExpression("oldObject")},
				},
				Validations: dispatchValidations,
			}
		}},
		{binding, func() {
			binding.Spec = admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
				PolicyName: DispatchServiceAccount, ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
			}
		}},
		{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: dispatchTokenSecret, Namespace: ns}}, nil},
	}
	for i := range objects {
		obj, mutate := objects[i].obj, objects[i].mutate
		switch o := obj.(type) {
		case *rbacv1.ClusterRole:
			mutate = func() { o.Rules = rules }
		case *rbacv1.ClusterRoleBinding:
			mutate = func() {
				o.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: DispatchServiceAccount}
				o.Subjects = []rbacv1.Subject{subject}
			}
		case *corev1.Secret:
			mutate = func() {
				o.Type = corev1.SecretTypeServiceAccountToken
				o.Annotations = map[string]string{corev1.ServiceAccountNameKey: DispatchServiceAccount}
			}
		}
		if _, err := controllerutil.CreateOrUpdate(ctx, cli, obj, func() error {
			mutate()
			obj.SetLabels(mergeLabels(obj.GetLabels(), labels))
			return nil
		}); err != nil {
			return nil, fmt.Errorf("setting up the dispatch credential (%T %s): %w", obj, obj.GetName(), err)
		}
	}

	var token []byte
	err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		secret := &corev1.Secret{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: ns, Name: dispatchTokenSecret}, secret); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		token = secret.Data[corev1.ServiceAccountTokenKey]
		return len(token) > 0, nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for the token of ServiceAccount %s/%s: %w", ns, DispatchServiceAccount, err)
	}
	return token, nil
}

// payloadExpression is CEL for: obj is an Opaque Secret named <Component>-payload and labelled
// with the cluster it was dispatched to.
func payloadExpression(obj string) string {
	return fmt.Sprintf("(!has(%[1]s.type) || %[1]s.type == 'Opaque') && %[1]s.metadata.name.endsWith(%[2]q) && "+
		"has(%[1]s.metadata.labels) && %[3]q in %[1]s.metadata.labels", obj, dispatchPayloadSuffix, oam.LabelComponentCluster)
}

func mergeLabels(have, want map[string]string) map[string]string {
	if have == nil {
		have = map[string]string{}
	}
	for k, v := range want {
		have[k] = v
	}
	return have
}

// PinTrustRoot copies the trust root the hub publishes onto the cluster spoke writes to, so that
// vela-agent there trusts only the trust lists that root signed.
func PinTrustRoot(ctx context.Context, hub, spoke client.Client) error {
	published := &corev1.ConfigMap{}
	if err := hub.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: dispatchTrustRoot}, published); err != nil {
		if kerrors.IsNotFound(err) {
			return fmt.Errorf("the hub has published no component trust root (%s/%s): is the EnableComponentDispatch gate on and vela-core running?", types.DefaultKubeVelaNS, dispatchTrustRoot)
		}
		return fmt.Errorf("reading the hub's component trust root: %w", err)
	}
	pinned := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: dispatchTrustRoot}}
	_, err := controllerutil.CreateOrUpdate(ctx, spoke, pinned, func() error {
		pinned.Data = published.Data
		return nil
	})
	if err != nil {
		return fmt.Errorf("pinning the hub's component trust root: %w", err)
	}
	return nil
}

// provisionDispatchCredential provisions over the operator's kubeconfig, never through the hub:
// it pins the hub's trust root, and swaps the credential the hub will hold for the dispatch
// credential's token.
func (clusterConfig *KubeClusterConfig) provisionDispatchCredential(ctx context.Context, hub client.Client) error {
	restConfig, err := clientcmd.NewDefaultClientConfig(*clusterConfig.Config, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return fmt.Errorf("reading the kubeconfig of cluster %s: %w", clusterConfig.ClusterName, err)
	}
	cli, err := client.New(restConfig, client.Options{Scheme: common.Scheme})
	if err != nil {
		return err
	}
	if err := PinTrustRoot(ctx, hub, cli); err != nil {
		return err
	}
	published := &corev1.ConfigMap{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: agentStatusKey}, published); err != nil {
		if kerrors.IsNotFound(err) {
			return fmt.Errorf("vela-agent on cluster %s has published no status key (%s/%s): install it, with the EnableComponentDispatch gate, before joining", clusterConfig.ClusterName, types.DefaultKubeVelaNS, agentStatusKey)
		}
		return err
	}
	clusterConfig.agentStatusKey = published.Data["key.id"] + ":" + published.Data["key.pub"]
	// The dispatch credential reads no namespaces, so the namespace is made here, not after.
	if ns := clusterConfig.CreateNamespace; ns != "" {
		if err := cli.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil && !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating namespace %s on cluster %s: %w", ns, clusterConfig.ClusterName, err)
		}
		clusterConfig.CreateNamespace = ""
	}
	token, err := ProvisionDispatchCredential(ctx, cli, 2*time.Minute)
	if err != nil {
		if kerrors.IsForbidden(err) {
			return fmt.Errorf("--dispatch-only needs a kubeconfig that may create RBAC and admission policies on cluster %s: %w", clusterConfig.ClusterName, err)
		}
		return err
	}
	clusterConfig.AuthInfo = &clientcmdapi.AuthInfo{Token: string(token)}
	clusterConfig.DispatchOnly = true
	clusterConfig.spokeConfig = restConfig
	return nil
}

// setVersionFromSpoke records the cluster's version, read over the join kubeconfig, on its
// virtual cluster on the hub.
func (clusterConfig *KubeClusterConfig) setVersionFromSpoke(ctx context.Context, hubConfig *rest.Config) error {
	dc, err := discovery.NewDiscoveryClientForConfig(clusterConfig.spokeConfig)
	if err != nil {
		return err
	}
	info, err := dc.ServerVersion()
	if err != nil {
		return fmt.Errorf("reading the version of cluster %s: %w", clusterConfig.ClusterName, err)
	}
	var cv types.ClusterVersion
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &cv); err != nil {
		return err
	}
	cli, err := client.New(hubConfig, client.Options{Scheme: common.Scheme})
	if err != nil {
		return err
	}
	vc, err := GetVirtualCluster(ctx, cli, clusterConfig.ClusterName)
	if err != nil {
		return fmt.Errorf("get virtual cluster: %w", err)
	}
	setClusterVersion(vc.Object, cv)
	return cli.Update(ctx, vc.Object)
}

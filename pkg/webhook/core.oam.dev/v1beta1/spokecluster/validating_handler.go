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

package spokecluster

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

var _ admission.Handler = &ValidatingHandler{}

// ValidatingHandler validates SpokeCluster resources on Create and Update.
// Client is an uncached reader (typically mgr.GetAPIReader()) so uniqueness
// checks see SpokeClusters that were just admitted and are not yet in the
// informer cache.
//
// GatewayNamespace is the cluster-gateway Secret namespace, where provider
// registrations live. Empty means the provider config is not checked against a
// schema, which keeps a handler built directly in a test working.
type ValidatingHandler struct {
	Client           client.Reader
	Decoder          admission.Decoder
	GatewayNamespace string
}

// Handle validates the SpokeCluster carried by the admission request.
func (h *ValidatingHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Resource.String() != v1beta1.SpokeClusterGVR.String() {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("expect resource to be %s", v1beta1.SpokeClusterGVR))
	}

	if req.Operation == admissionv1.Create || req.Operation == admissionv1.Update {
		sc := &v1beta1.SpokeCluster{}
		if err := h.Decoder.Decode(req, sc); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		// An update that leaves spec and the setting annotations alone, such as
		// the controller releasing its finalizer or writing status, cannot make
		// the object any worse. It is admitted before Validate, so a stored
		// object that no longer validates (one written with the removed aws arm,
		// say) can still be deleted.
		old := &v1beta1.SpokeCluster{}
		isUpdate := req.Operation == admissionv1.Update && h.Decoder.DecodeRaw(req.OldObject, old) == nil
		if isUpdate && apiequality.Semantic.DeepEqual(old.Spec, sc.Spec) {
			if !credential.SettingAnnotationsChanged(old.Annotations, sc.Annotations) {
				return admission.ValidationResponse(true, "")
			}
			// Only the settings changed: check them alone, so a stored object
			// that no longer validates for another reason can still be tuned.
			if errs := ValidateSettingAnnotations(sc.Annotations); len(errs) > 0 {
				return admission.Denied(errs.ToAggregate().Error())
			}
			return admission.ValidationResponse(true, "")
		}
		if errs := Validate(sc); len(errs) > 0 {
			return admission.Denied(errs.ToAggregate().Error())
		}
		if errs := h.validateClusterScopedUniqueness(ctx, sc); len(errs) > 0 {
			return admission.Denied(errs.ToAggregate().Error())
		}
		// The credential checks read objects that can change after admission.
		// An update that leaves the credential alone must not fail on them;
		// reconcile reports such a change instead.
		if isUpdate && apiequality.Semantic.DeepEqual(old.Spec.Credential, sc.Spec.Credential) {
			return admission.ValidationResponse(true, "")
		}
		validateArm := h.validateProviderConfig
		if sc.Spec.Credential.Type == v1beta1.CredentialTypeKubeconfig {
			validateArm = h.validateKubeconfig
		}
		warnings, err := validateArm(ctx, sc)
		if err != nil {
			return admission.Denied(err.Error())
		}
		return admission.ValidationResponse(true, "").WithWarnings(warnings...)
	}

	return admission.ValidationResponse(true, "")
}

// validateKubeconfig checks the kubeconfig a kubeconfig spoke refers to with
// the same credential checks reconcile applies, so an exec block, a pasted EKS
// token or a missing credential is refused when the SpokeCluster is applied.
// The Secret is read with Client, which is uncached. A Secret or key that does
// not exist yet admits with a warning: reconcile checks it again when it
// appears, and on every change after that.
func (h *ValidatingHandler) validateKubeconfig(ctx context.Context, sc *v1beta1.SpokeCluster) ([]string, error) {
	kc := sc.Spec.Credential.Kubeconfig
	if kc == nil || h.Client == nil {
		return nil, nil
	}
	key := kc.SecretRef.Key
	if key == "" {
		key = credential.DefaultKubeconfigSecretKey
	}
	// Validate has already refused a secretRef into another namespace.
	name := types.NamespacedName{Namespace: sc.Namespace, Name: kc.SecretRef.Name}
	path := field.NewPath("spec", "credential", "kubeconfig", "secretRef")
	secret := &corev1.Secret{}
	if err := h.Client.Get(ctx, name, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return []string{fmt.Sprintf("kubeconfig Secret %s does not exist yet; its kubeconfig was not checked at admission", name)}, nil
		}
		return nil, fmt.Errorf("%s: failed to read kubeconfig Secret %s: %w", path, name, err)
	}
	raw := secret.Data[key]
	if len(raw) == 0 {
		return []string{fmt.Sprintf("kubeconfig Secret %s has no data at key %q; its kubeconfig was not checked at admission", name, key)}, nil
	}
	if err := credential.CheckKubeconfigCredential(raw); err != nil {
		return nil, fmt.Errorf("%s: kubeconfig Secret %s key %q: %w", path, name, key, err)
	}
	return nil, nil
}

// validateProviderConfig checks a provider spoke's config against the schema
// in the provider's registration.
//
// An error refuses the SpokeCluster. A warning admits it: that is the outcome
// whenever there is no config or no usable schema to check (see
// checkProviderConfig). The provider checks the config again on every request,
// so admitting here never lets a bad config reach a cloud.
func (h *ValidatingHandler) validateProviderConfig(ctx context.Context, sc *v1beta1.SpokeCluster) ([]string, error) {
	ref, err := credential.ProviderRefFor(sc.Spec.Credential)
	if err != nil {
		return nil, err
	}
	if ref == nil || h.Client == nil || h.GatewayNamespace == "" {
		return nil, nil
	}
	// The schema check runs on the merged config, the one the gateway Secret
	// will hold. A reference that cannot be resolved yet admits with a warning:
	// the object may be applied after the SpokeCluster, and reconcile reports
	// ConfigRefNotFound until it is.
	config, err := credential.MergedConfig(ctx, h.Client, sc)
	if err != nil {
		return []string{fmt.Sprintf("provider %q: %v; the provider config is checked at reconcile, not at admission", ref.Name, err)}, nil
	}
	return h.checkProviderConfig(ctx, ref.Name, config)
}

// checkProviderConfig checks an already merged provider config against the
// schema.json of the provider's registration Secret, found by label in the
// gateway namespace as cluster-gateway finds it. No registration, two
// registrations, or a registration with no usable schema admits with a
// warning: cluster-gateway refuses all three with ProviderNotRegistered, and
// the SpokeCluster reports that once it reconciles.
func (h *ValidatingHandler) checkProviderConfig(ctx context.Context, provider string, config []byte) ([]string, error) {
	list := &corev1.SecretList{}
	if err := h.Client.List(ctx, list, client.InNamespace(h.GatewayNamespace),
		client.MatchingLabels{credential.LabelKeyProviderRegistration: provider}); err != nil {
		return nil, fmt.Errorf("failed to look up the registration of provider %q in namespace %q: %w", provider, h.GatewayNamespace, err)
	}
	notChecked := func(why string) []string {
		return []string{fmt.Sprintf("provider %q %s; the provider config was not checked at admission", provider, why)}
	}
	switch len(list.Items) {
	case 0:
		return notChecked(fmt.Sprintf("is not registered (no Secret labelled %s=%s in namespace %q); the SpokeCluster will report ProviderNotRegistered until the provider is installed",
			credential.LabelKeyProviderRegistration, provider, h.GatewayNamespace)), nil
	case 1:
	default:
		names := make([]string, 0, len(list.Items))
		for i := range list.Items {
			names = append(names, list.Items[i].Name)
		}
		sort.Strings(names)
		return notChecked(fmt.Sprintf("has %d registrations in namespace %q (%s); cluster-gateway uses none of them until one is left",
			len(list.Items), h.GatewayNamespace, strings.Join(names, ", "))), nil
	}
	registration := &list.Items[0]
	schema := registration.Data[credential.RegistrationKeySchema]
	if len(schema) == 0 {
		return notChecked(fmt.Sprintf("registration %s/%s has no %s",
			registration.Namespace, registration.Name, credential.RegistrationKeySchema)), nil
	}
	schemaErr, configErr := credential.CheckProviderConfig(schema, config)
	if schemaErr != nil {
		return notChecked(fmt.Sprintf("registration %s/%s has an unusable %s (%v)",
			registration.Namespace, registration.Name, credential.RegistrationKeySchema, schemaErr)), nil
	}
	if configErr != nil {
		path := field.NewPath("spec", "credential", "credentialProvider", "config")
		return nil, fmt.Errorf("%s: does not match the schema of provider %q: %w", path, provider, configErr)
	}
	return unlistedIdentity(registration, config), nil
}

// unlistedIdentity warns when the config asks for an identity that the
// registration's identities key does not list. The provider refuses such a
// call with ConfigInvalid; the warning says so at apply time. A registration
// without the key does not say which identities it has, and a config without
// identity takes the provider's default, which the webhook does not know.
func unlistedIdentity(registration *corev1.Secret, config []byte) []string {
	listed, ok := registration.Data[credential.RegistrationKeyIdentities]
	if !ok {
		return nil
	}
	var c struct {
		Identity string `json:"identity"`
	}
	if err := json.Unmarshal(config, &c); err != nil || c.Identity == "" {
		return nil
	}
	if slices.Contains(strings.Split(string(listed), ","), c.Identity) {
		return nil
	}
	return []string{fmt.Sprintf("provider %q has no identity %q (registration %s/%s lists %q); the SpokeCluster will report ConfigInvalid",
		registration.Labels[credential.LabelKeyProviderRegistration], c.Identity, registration.Namespace, registration.Name, string(listed))}
}

// validateClusterScopedUniqueness enforces the identity constraint that spans
// namespaces: SpokeCluster metadata.name, which keys the gateway Secret.
func (h *ValidatingHandler) validateClusterScopedUniqueness(ctx context.Context, sc *v1beta1.SpokeCluster) field.ErrorList {
	if h.Client == nil {
		return nil
	}
	list := &v1beta1.SpokeClusterList{}
	if err := h.Client.List(ctx, list); err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("metadata", "name"),
			fmt.Errorf("failed to list SpokeClusters for uniqueness checks: %w", err))}
	}
	return checkUniqueName(sc, list)
}

func checkUniqueName(sc *v1beta1.SpokeCluster, list *v1beta1.SpokeClusterList) field.ErrorList {
	for i := range list.Items {
		other := &list.Items[i]
		if other.Name != sc.Name {
			continue
		}
		if other.Namespace == sc.Namespace {
			continue
		}
		// The other SpokeCluster's namespace is left out: the requester may not be
		// allowed to see that namespace, and a platform admin can find it with -A.
		return field.ErrorList{field.Duplicate(field.NewPath("metadata", "name"),
			fmt.Sprintf("SpokeCluster name %q is already used in another namespace; names must be unique cluster-wide because the gateway Secret is keyed by name alone",
				sc.Name))}
	}
	return nil
}

// RegisterValidatingHandler registers the SpokeCluster validating webhook on
// the given manager's webhook server.
func RegisterValidatingHandler(mgr manager.Manager) {
	mgr.GetWebhookServer().Register("/validating-core-oam-dev-v1beta1-spokeclusters", &webhook.Admission{
		Handler: &ValidatingHandler{
			Client:  mgr.GetAPIReader(),
			Decoder: admission.NewDecoder(mgr.GetScheme()),
			// Resolved by the caller before the manager is built (see
			// cmd/cluster-core/app), so it is final by the time this runs.
			GatewayNamespace: multicluster.ClusterGatewaySecretNamespace,
		},
	})
}

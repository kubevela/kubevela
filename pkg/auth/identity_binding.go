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

package auth

import (
	"sync"

	k8stypes "k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// unboundSignatures holds, for each Application CheckIdentityBinding last found with a signature
// that is not bound to it, that signature. Every identity read in this process refuses an
// identity that carries it. The verdict is kept in memory, not written to the Application: a
// write that decodes the stored object back into a copy (a status update, say) brings the
// signature back into the copy, but not its trust, and the stored Application is left as it is,
// so a signature a later check finds bound (after a release that digests the spec as the one
// that signed it, or a signature made again) is trusted again.
var unboundSignatures sync.Map // k8stypes.NamespacedName -> string

// CheckIdentityBinding decides whether the signature on app's identity is bound to app: made for
// this object, not an earlier one of its name, and for its spec. Call it on the Application as
// read from the API server, before anything changes its spec in memory (policy transforms, a
// pinned revision). Until the next call for the Application, an identity that carries a
// signature found not bound is not acted as, in any copy of the Application: it runs as the
// default user. It does not change app. It reports whether the signature was found not bound,
// and does nothing unless AuthenticateApplication and VerifyApplicationIdentity are on.
func CheckIdentityBinding(app *v1beta1.Application) bool {
	key := k8stypes.NamespacedName{Namespace: app.Namespace, Name: app.Name}
	sig, signed := app.GetAnnotations()[oam.AnnotationApplicationIdentitySignature]
	if !signed || !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) ||
		!utilfeature.DefaultMutableFeatureGate.Enabled(features.VerifyApplicationIdentity) {
		unboundSignatures.Delete(key)
		return false
	}
	err := signature.Bound(app)
	if err == nil {
		if _, was := unboundSignatures.LoadAndDelete(key); was {
			klog.InfoS("Acting again as the identity an Application records: its signature is bound to it", "application", klog.KObj(app))
		}
		return false
	}
	if previous, was := unboundSignatures.Swap(key, sig); !was || previous != sig {
		klog.InfoS("Not acting as the identity an Application records: its signature is not for the Application as it is",
			"application", klog.KObj(app), "reason", err.Error())
	}
	return true
}

// ForgetIdentityBinding drops the verdict CheckIdentityBinding keeps for an Application that is
// gone.
func ForgetIdentityBinding(namespace, name string) {
	unboundSignatures.Delete(k8stypes.NamespacedName{Namespace: namespace, Name: name})
}

// foundUnbound reports whether the signature obj carries is the one CheckIdentityBinding last
// found not bound to the Application of obj's namespace and name.
func foundUnbound(annotations map[string]string, namespace, name string) bool {
	sig, signed := annotations[oam.AnnotationApplicationIdentitySignature]
	if !signed {
		return false
	}
	unbound, ok := unboundSignatures.Load(k8stypes.NamespacedName{Namespace: namespace, Name: name})
	return ok && unbound == sig
}

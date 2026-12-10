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

package auth

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
)

const (
	// DefaultAuthenticateGroupPattern default value of groups patterns for authentication
	DefaultAuthenticateGroupPattern = types.KubeVelaName + ":*"
)

var (
	// AuthenticationWithUser flag for enable the authentication of User in requests
	AuthenticationWithUser = false
	// AuthenticationDefaultUser the default user to use while no User is set in application
	AuthenticationDefaultUser = user.Anonymous
	// AuthenticationGroupPattern pattern for the authentication of Group in requests
	AuthenticationGroupPattern = DefaultAuthenticateGroupPattern

	// SignIdentity records, on obj, the mutating webhook's signature over the identity obj
	// carries. The signature is bound to obj's namespace and name, to spec, the Application's
	// spec, and to uid, the Application's UID (empty at a create, which has none yet: the time of
	// signing is bound instead). It is nil in a process that does not sign.
	SignIdentity func(obj *metav1.ObjectMeta, spec *v1beta1.ApplicationSpec, uid k8stypes.UID)
	// VerifyIdentity reports whether the identity an Application carries bears a signature of
	// the mutating webhook, for an Application of its namespace and name. That the signature
	// is for this object and its spec is DropUnboundIdentity's to check, on the Application
	// as read from the API server. It is nil in a process that cannot verify one, and no identity is
	// trusted then while the VerifyApplicationIdentity gate is on.
	VerifyIdentity func(obj *metav1.ObjectMeta) bool
)

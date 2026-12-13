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
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"

	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const (
	groupSeparator = ","
)

// IdentityAnnotations are the annotations the identity an Application runs as is read from,
// and the signature over them. They are the mutating webhook's to write, from the request:
// nothing else that writes an Application's metadata, such as policy output, may set or remove
// them, or carry them along.
var IdentityAnnotations = []string{
	oam.AnnotationApplicationUsername,
	oam.AnnotationApplicationGroup,
	oam.AnnotationApplicationServiceAccountName,
	oam.AnnotationApplicationIdentitySignature,
}

// CarryIdentity makes to run as what from runs as: it sets to's identity annotations to
// from's, absent ones included. A copy of an Application, such as the one a revision holds,
// keeps the identity of the day it was made; the live Application has the one it runs as now.
func CarryIdentity(from, to *metav1.ObjectMeta) {
	for _, key := range IdentityAnnotations {
		if value, ok := from.GetAnnotations()[key]; ok {
			metav1.SetMetaDataAnnotation(to, key, value)
		} else {
			delete(to.Annotations, key)
		}
	}
}

// ContextWithUserInfo inject username & group from app annotations into context
// If serviceAccount is set and username is empty, identity will user the serviceAccount
func ContextWithUserInfo(ctx context.Context, app *v1beta1.Application) context.Context {
	if app == nil {
		return ctx
	}
	return request.WithUser(ctx, GetUserInfoInAnnotation(&app.ObjectMeta))
}

// MonitorContextWithUserInfo inject username & group from app annotations into monitor context
func MonitorContextWithUserInfo(ctx monitorContext.Context, app *v1beta1.Application) monitorContext.Context {
	_ctx := ctx.GetContext()
	authCtx := ContextWithUserInfo(_ctx, app)
	ctx.SetContext(authCtx)
	return ctx
}

// ContextClearUserInfo clear user info in context
func ContextClearUserInfo(ctx context.Context) context.Context {
	return request.WithUser(ctx, nil)
}

// UserInfoOf is u as the UserInfo a SubjectAccessReview asks about.
func UserInfoOf(u user.Info) authv1.UserInfo {
	info := authv1.UserInfo{Username: u.GetName(), UID: u.GetUID(), Groups: u.GetGroups()}
	if extra := u.GetExtra(); len(extra) > 0 {
		info.Extra = make(map[string]authv1.ExtraValue, len(extra))
		for k, v := range extra {
			info.Extra[k] = authv1.ExtraValue(v)
		}
	}
	return info
}

// NamedUserFrom is the user the context carries when it carries one with a name: the user
// the impersonating round tripper acts as. A context without one, or with an empty name (an
// Application reconciled with the AuthenticateApplication gate off), is the controller's own.
func NamedUserFrom(ctx context.Context) (user.Info, bool) {
	u, ok := request.UserFrom(ctx)
	if !ok || u == nil || u.GetName() == "" {
		return nil, false
	}
	return u, true
}

// SetUserInfoInAnnotation records the requester as the Application's identity: their username
// when authentication.withUser is on, and their groups matching the group pattern that read back
// unchanged. With withUser off no username is kept, so the Application runs as the default user
// whatever it was given.
func SetUserInfoInAnnotation(obj *metav1.ObjectMeta, userInfo authv1.UserInfo) {
	if AuthenticationWithUser {
		metav1.SetMetaDataAnnotation(obj, oam.AnnotationApplicationUsername, userInfo.Username)
	} else {
		delete(obj.Annotations, oam.AnnotationApplicationUsername)
	}
	admitted := groupAdmitter()
	var groups []string
	for _, group := range userInfo.Groups {
		if admitted(group) && roundTrips(group) {
			groups = append(groups, group)
		}
	}
	metav1.SetMetaDataAnnotation(obj, oam.AnnotationApplicationGroup, strings.Join(groups, groupSeparator))
}

// roundTrips reports whether group reads back from the group annotation as itself: the
// annotation is split on the separator, each group trimmed and empty ones dropped, so an empty
// group, one holding the separator or one with whitespace around it does not read back as stamped.
func roundTrips(group string) bool {
	return group != "" && !strings.Contains(group, groupSeparator) && strings.TrimSpace(group) == group
}

// groupMatcher is the group pattern as last compiled, kept so that reading an Application's
// identity, which every reconcile does, compiles nothing while the pattern stays the same.
var groupMatcher struct {
	sync.Mutex
	pattern string
	matches func(group string) bool
}

// groupAdmitter reports, for the group pattern in force, whether a group is one an Application
// may run with. The webhook stamps only such groups and the controller acts only as such, so a
// group the pattern excludes is acted as from neither a request nor a stored annotation.
func groupAdmitter() func(group string) bool {
	groupMatcher.Lock()
	defer groupMatcher.Unlock()
	if groupMatcher.matches == nil || groupMatcher.pattern != AuthenticationGroupPattern {
		groupMatcher.pattern = AuthenticationGroupPattern
		// CheckGroupPattern refuses, at start, a pattern that does not compile.
		groupMatcher.matches = regexp.MustCompile(groupPatternExpr(AuthenticationGroupPattern)).MatchString
	}
	return groupMatcher.matches
}

// groupPatternExpr is the regular expression a group pattern stands for: each * is any run of
// characters, and the pattern is matched anywhere in a group. The start-up check and the match
// both compile this one expression, so a pattern that passes the check is one that matches.
func groupPatternExpr(pattern string) string {
	return strings.ReplaceAll(pattern, "*", ".*")
}

// CheckGroupPattern reports a group pattern that cannot be matched against. The pattern is
// read on every reconcile, so one that does not compile is refused at start instead.
func CheckGroupPattern() error {
	if _, err := regexp.Compile(groupPatternExpr(AuthenticationGroupPattern)); err != nil {
		return fmt.Errorf("--authentication-group-pattern %q is not a pattern groups can be matched against: %w", AuthenticationGroupPattern, err)
	}
	return nil
}

// identityTrusted reports whether the identity obj records may be acted as: always, unless the
// VerifyApplicationIdentity gate asks for the webhook's signature and none verifies, or the one
// obj carries was found not bound to the Application (CheckIdentityBinding).
func identityTrusted(obj *metav1.ObjectMeta) bool {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.VerifyApplicationIdentity) {
		return true
	}
	if foundUnbound(obj.GetAnnotations(), obj.GetNamespace(), obj.GetName()) {
		return false
	}
	return VerifyIdentity != nil && VerifyIdentity(obj)
}

// DropUnboundIdentity removes, from app as this process holds it, an identity signature that is
// not for app as it is: one made for an earlier Application of its name, or for another spec
// than app's, as when the spec was changed by a write the webhook did not stamp. The signature
// itself, and so the identity, is checked wherever the identity is read; that it is bound to
// the object and its spec can be checked only where the spec is the one stored, so call this on
// an Application as read from the API server, before anything changes its spec in memory
// (policy transforms, a pinned revision). Without the signature the identity is not trusted and
// the Application runs as the default user. It reports whether it removed one.
//
// The removal holds only for this copy: any write whose response is decoded into app (a status
// update, say) brings the stored signature back. It is for a copy that is only read, as in
// admission; code that writes app and then acts as its identity uses CheckIdentityBinding, whose
// verdict holds for every copy.
func DropUnboundIdentity(app *v1beta1.Application) bool {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) ||
		!utilfeature.DefaultMutableFeatureGate.Enabled(features.VerifyApplicationIdentity) {
		return false
	}
	if _, signed := app.GetAnnotations()[oam.AnnotationApplicationIdentitySignature]; !signed {
		return false
	}
	err := signature.Bound(app)
	if err == nil {
		return false
	}
	klog.InfoS("Not acting as the identity an Application records: its signature is not for the Application as it is",
		"application", klog.KObj(app), "reason", err.Error())
	delete(app.Annotations, oam.AnnotationApplicationIdentitySignature)
	return true
}

// RecordedUser is the author obj records, as a SubjectAccessReview asks about them: its username
// and groups. A recorded identity that is not trusted is not the author: the Application runs as
// the default user, and that is who is reported, so a check is still made against it. ok is true
// when AuthenticateApplication is on, the username is stamped (authentication.withUser) and obj
// records one. The mutating webhook then stamps it from the
// request for every writer but KubeVela's own, whose Applications keep the annotations it wrote.
func RecordedUser(obj *metav1.ObjectMeta) (authv1.UserInfo, bool) {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) || !AuthenticationWithUser ||
		obj.GetAnnotations()[oam.AnnotationApplicationUsername] == "" {
		return authv1.UserInfo{}, false
	}
	author := GetUserInfoInAnnotation(obj)
	return authv1.UserInfo{Username: author.GetName(), Groups: author.GetGroups()}, true
}

// GetUserInfoInAnnotation is the identity an Application runs as, from its annotations: the
// username, else the service account named, else, with AuthenticateApplication on, the default
// user. With AuthenticateApplication on and authentication.withUser off, it is always the default
// user: the webhook keeps no username in that mode, so one found here was not stamped by it.
//
// With AuthenticateApplication on the groups are held to the group pattern again, as the webhook
// holds them when it stamps. This only drops a group the pattern in force excludes, such as one
// stamped before the pattern was narrowed. It does not show that the webhook stamped the
// identity: for a write the webhook did not see, the username and any group the pattern admits
// are still the writer's to choose.
// With VerifyApplicationIdentity on as well, an identity that does not bear the webhook's
// signature is not acted as at all: the Application runs as the default user.
func GetUserInfoInAnnotation(obj *metav1.ObjectMeta) user.Info {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	authenticated := utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication)
	if authenticated && !identityTrusted(obj) {
		return &user.DefaultInfo{Name: AuthenticationDefaultUser}
	}

	name := annotations[oam.AnnotationApplicationUsername]
	if serviceAccountName := annotations[oam.AnnotationApplicationServiceAccountName]; serviceAccountName != "" && name == "" {
		name = fmt.Sprintf("system:serviceaccount:%s:%s", obj.GetNamespace(), serviceAccountName)
	}
	if authenticated && !AuthenticationWithUser {
		name = ""
	}

	if name == "" && authenticated {
		name = AuthenticationDefaultUser
	}

	admitted := func(string) bool { return true }
	if authenticated {
		admitted = groupAdmitter()
	}
	groups := []string{}
	for _, group := range strings.Split(annotations[oam.AnnotationApplicationGroup], groupSeparator) {
		// Trimmed before it is matched and kept: a group acted as with a space around it is one
		// no RoleBinding names.
		if group = strings.TrimSpace(group); group != "" && admitted(group) {
			groups = append(groups, group)
		}
	}
	return &user.DefaultInfo{Name: name, Groups: groups}
}

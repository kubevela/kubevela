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

	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const (
	groupSeparator = ","
)

// IdentityAnnotations are the annotations the identity an Application runs as is read from.
// They are the mutating webhook's to write, from the request: nothing else that writes an
// Application's metadata, such as policy output, may set or remove them.
var IdentityAnnotations = []string{
	oam.AnnotationApplicationUsername,
	oam.AnnotationApplicationGroup,
	oam.AnnotationApplicationServiceAccountName,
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
// when authentication.withUser is on, and their groups matching the group pattern. With withUser
// off no username is kept, so the Application runs as the default user whatever it was given.
func SetUserInfoInAnnotation(obj *metav1.ObjectMeta, userInfo authv1.UserInfo) {
	if AuthenticationWithUser {
		metav1.SetMetaDataAnnotation(obj, oam.AnnotationApplicationUsername, userInfo.Username)
	} else {
		delete(obj.Annotations, oam.AnnotationApplicationUsername)
	}
	admitted := groupAdmitter()
	var groups []string
	for _, group := range userInfo.Groups {
		if admitted(group) {
			groups = append(groups, group)
		}
	}
	metav1.SetMetaDataAnnotation(obj, oam.AnnotationApplicationGroup, strings.Join(groups, groupSeparator))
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

// RecordedUser is the author obj records, as a SubjectAccessReview asks about them: its username
// and groups. ok is true when AuthenticateApplication is on, the username is stamped
// (authentication.withUser) and obj records one. The mutating webhook then stamps it from the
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
func GetUserInfoInAnnotation(obj *metav1.ObjectMeta) user.Info {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	authenticated := utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication)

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

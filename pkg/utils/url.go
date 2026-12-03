/*
Copyright 2021 The KubeVela Authors.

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

package utils

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// ParseAPIServerEndpoint automatically construct the full url of APIServer
// It will patch port and scheme if not exists
func ParseAPIServerEndpoint(server string) (string, error) {
	r := regexp.MustCompile(`^((?P<scheme>http|https)://)?(?P<host>[^:\s]+)(:(?P<port>[0-9]+))?$`)
	if !r.MatchString(server) {
		return "", fmt.Errorf("invalid endpoint url: %s", server)
	}
	var scheme, port, host string
	results := r.FindStringSubmatch(server)
	for i, name := range r.SubexpNames() {
		switch name {
		case "scheme":
			scheme = results[i]
		case "host":
			host = results[i]
		case "port":
			port = results[i]
		}
	}
	if scheme == "" {
		if port == "80" {
			scheme = "http"
		} else {
			scheme = "https"
		}
	}
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	return fmt.Sprintf("%s://%s:%s", scheme, host, port), nil
}

// IsValidURL checks whether the given string is a valid URL or not
func IsValidURL(strURL string) bool {
	_, err := url.ParseRequestURI(strURL)
	if err != nil {
		return false
	}
	u, err := url.Parse(strURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	return true
}

// JoinURL join baseURL and subPath to be new URL
func JoinURL(baseURL, subPath string) (string, error) {
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	parsedURL.RawPath = path.Join(parsedURL.RawPath, subPath)
	parsedURL.Path = path.Join(parsedURL.Path, subPath)
	URL := parsedURL.String()
	return URL, nil
}

// urlInText matches a URL with a scheme in free text, up to the next space or
// quote.
var urlInText = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)

// RedactURLUserinfo removes the userinfo, which can hold a password or a token,
// from every URL in s, a URL inside another's query included, so that s can be
// printed or logged.
func RedactURLUserinfo(s string) string {
	return urlInText.ReplaceAllStringFunc(s, func(raw string) string {
		redacted := redactUserinfo(raw)
		scheme := URLScheme(redacted)
		return scheme + RedactURLUserinfo(redacted[len(scheme):])
	})
}

// redactUserinfo removes the userinfo from one URL with a scheme: up to the
// authority's last "@", since a password written unescaped can hold one. A
// user:password whose password holds an unescaped "/", "?" or "#" runs past
// where the authority seems to end, so it is cut at the first later "@"
// followed by a host. An authority that reads as host:port holds no
// password, so its scan stops at a nested URL; one that does not is
// credentials, scanned past a "://" the password may hold. A bracketed IPv6
// host has no such password.
func redactUserinfo(raw string) string {
	scheme := URLScheme(raw)
	rest := raw[len(scheme):]
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		return scheme + rest[i+1:]
	}
	user, port, ok := strings.Cut(authority, ":")
	if !ok || user == "" || strings.HasPrefix(authority, "[") || len(authority) == len(rest) {
		return raw
	}
	numericPort := strings.Trim(port, "0123456789") == ""
	for i := len(authority); i < len(rest); i++ {
		if numericPort && strings.HasPrefix(rest[i:], "://") {
			break
		}
		if rest[i] == '@' && hostLike(rest[i+1:]) {
			return scheme + rest[i+1:]
		}
	}
	return raw
}

// hostLike reports whether s starts with what reads as a host: a name with a
// dot, IPv6 brackets, localhost, or a name with a numeric port. A digest such
// as sha256:abc, or a version such as v1, does not.
func hostLike(s string) bool {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if strings.HasPrefix(s, "sha256:") || strings.HasPrefix(s, "sha512:") {
		return false
	}
	return s == "localhost" || strings.HasPrefix(s, "[") || strings.Contains(s, ".") || hostPort.MatchString(s)
}

// hostPort matches a host without a dot that carries a numeric port, such as
// registry:5000.
var hostPort = regexp.MustCompile(`^[a-zA-Z0-9-]+:[0-9]+$`)

// urlScheme matches a URL's scheme and its "://" at the start of a string.
var urlScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)

// URLScheme returns the scheme of raw with its "://", or "" when raw starts
// with none, as an OCI reference written bare does. A "://" later in raw,
// such as in a password, is not a scheme.
func URLScheme(raw string) string {
	return urlScheme.FindString(raw)
}

// RedactRegistryURL removes the userinfo from one registry URL, including an
// OCI reference written with no scheme, such as user:pass@host/repo. The
// userinfo runs to the last "@" that does not start a digest, since a
// password written unescaped can hold "/", "?" or "#".
func RedactRegistryURL(raw string) string {
	scheme := URLScheme(raw)
	rest := raw[len(scheme):]
	if _, host, ok := CutRegistryUserinfo(rest); ok {
		return scheme + host
	}
	return raw
}

// CutRegistryUserinfo splits a registry URL with its scheme removed at the
// last "@" that does not start a digest, returning the userinfo before it and
// the rest after it; ok is false when there is no such "@".
func CutRegistryUserinfo(rest string) (userinfo, host string, ok bool) {
	for i := len(rest) - 1; i >= 0; i-- {
		if rest[i] == '@' && !strings.HasPrefix(rest[i+1:], "sha256:") && !strings.HasPrefix(rest[i+1:], "sha512:") {
			return rest[:i], rest[i+1:], true
		}
	}
	return "", rest, false
}

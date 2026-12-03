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

// urlUserinfo matches the userinfo of a URL with a scheme, such as the
// "git:token@" of https://git:token@host/repo.git, up to the authority's last
// "@", since a password written unescaped can hold one.
var urlUserinfo = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*://)[^/?#\s"'<>]+@`)

// RedactURLUserinfo removes the userinfo, which can hold a password or a token,
// from every URL in s, so that s can be printed or logged.
func RedactURLUserinfo(s string) string {
	return urlUserinfo.ReplaceAllString(s, "${1}")
}

// RedactRegistryURL removes the userinfo from one registry URL, including an
// OCI reference written with no scheme, such as user:pass@host/repo. The
// userinfo runs to the last "@" that does not start a digest, since a
// password written unescaped can hold "/", "?" or "#".
func RedactRegistryURL(raw string) string {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		scheme, rest = "", raw
	} else {
		scheme += "://"
	}
	for i := len(rest) - 1; i >= 0; i-- {
		if rest[i] == '@' && !strings.HasPrefix(rest[i+1:], "sha256:") && !strings.HasPrefix(rest[i+1:], "sha512:") {
			return scheme + rest[i+1:]
		}
	}
	return raw
}

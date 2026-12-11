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

package credential

import (
	"context"
	"net"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The suite's BeforeSuite resolves every hostname to TEST-NET-3, so these specs do
// not depend on ambient DNS. The rebinding contexts override lookupIPs per spec.

var _ = Describe("ValidateSpokeEndpoint", func() {
	DescribeTable("allows", func(ep string) {
		Expect(ValidateSpokeEndpoint(ep)).To(Succeed(), "ValidateSpokeEndpoint(%q), want nil", ep)
	},
		EntryDescription("%q"),
		// Public / cloud API hostnames (AWS EKS shapes)
		Entry(nil, "https://ABCDEF123.gr7.us-west-2.eks.amazonaws.com"),
		Entry(nil, "https://ABCDEF123.gr7.us-west-2.eks.amazonaws.com:443"),
		Entry(nil, "https://ABCDEF123.gr7.us-west-2.eks.amazonaws.com:6443"),
		Entry(nil, "https://my-cluster.privatelink.eks.amazonaws.com"),
		Entry(nil, "https://my-cluster.privatelink.us-east-1.eks.amazonaws.com"),
		Entry(nil, "https://ABCDEF.yl4.us-east-1.eks.amazonaws.com/"),
		// Other cloud / on-prem FQDNs (deny-list must not block these)
		Entry(nil, "https://api.example.com:6443"),
		Entry(nil, "https://k8s.corp.example:6443"),
		Entry(nil, "https://my-aks-dns-abc123.hcp.eastus.azmk8s.io:443"),
		Entry(nil, "https://xx.yy.zz.container.googleapis.com"),
		// RFC1918 / Docker / k3d container IPs (real spoke API servers)
		Entry(nil, "https://172.25.0.2:6443"),
		Entry(nil, "https://172.16.0.1:6443"),
		Entry(nil, "https://172.31.255.255:6443"),
		Entry(nil, "https://10.0.0.5:6443"),
		Entry(nil, "https://10.255.255.255:6443"),
		Entry(nil, "https://192.168.1.10:6443"),
		Entry(nil, "https://192.168.0.1:6443"),
		Entry(nil, "https://10.42.0.1:6443"),
		Entry(nil, "https://10.43.0.1:6443"),
		// CGNAT / other non-blocked private-ish ranges we intentionally allow
		Entry(nil, "https://100.64.0.1:6443"),
		// Path/query on a legitimate endpoint must not change the verdict
		Entry(nil, "https://api.example.com:6443/version"),
		Entry(nil, "https://172.25.0.2:6443/?x=1"),
		// Trailing-dot FQDN (DNS root) should still allow non-blocked names
		Entry(nil, "https://api.example.com.:6443"),
		// Mixed-case hostname (policy lowercases for name checks)
		Entry(nil, "https://API.Example.COM:6443"),
	)

	DescribeTable("denies", func(ep, want string) {
		err := ValidateSpokeEndpoint(ep)
		Expect(err).To(HaveOccurred(), "ValidateSpokeEndpoint(%q) = nil, want error containing %q", ep, want)
		Expect(strings.ToLower(err.Error())).To(ContainSubstring(strings.ToLower(want)))
	},
		EntryDescription("%q: %q"),
		Entry(nil, "", "empty"),
		Entry(nil, "http://172.25.0.2:6443", "https"),
		Entry(nil, "HTTP://172.25.0.2:6443", "https"),
		Entry(nil, "ftp://api.example.com", "https"),
		Entry(nil, "https://", "no host"),
		// Userinfo is refused outright so it never reaches the gateway Secret or logs
		Entry(nil, "https://token@api.example.com:6443", "userinfo"),
		Entry(nil, "https://admin:s3cret@api.example.com:6443", "userinfo"),
		Entry(nil, "https:///path-only", "no host"),
		// Loopback / unspecified
		Entry(nil, "https://127.0.0.1:6443", "blocked"),
		Entry(nil, "https://127.0.0.1", "blocked"),
		Entry(nil, "https://127.255.255.255:6443", "blocked"),
		Entry(nil, "https://0.0.0.0:6443", "unspecified"),
		Entry(nil, "https://0.0.0.0", "unspecified"),
		Entry(nil, "https://[::]:6443", "unspecified"),
		Entry(nil, "https://localhost:6443", "loopback"),
		Entry(nil, "https://LOCALHOST", "loopback"),
		Entry(nil, "https://LocalHost:443", "loopback"),
		Entry(nil, "https://[::1]:6443", "blocked"),
		Entry(nil, "https://[::1]", "blocked"),
		// Link-local / cloud metadata
		Entry(nil, "https://169.254.169.254/", "blocked"),
		Entry(nil, "https://169.254.169.254/latest/meta-data/", "blocked"),
		Entry(nil, "https://169.254.169.254:80/", "blocked"),
		Entry(nil, "https://169.254.0.1:6443", "blocked"),
		Entry(nil, "https://169.254.255.255/", "blocked"),
		Entry(nil, "https://100.100.100.200/", "blocked"),
		Entry(nil, "https://100.100.100.200:80/latest/meta-data/", "blocked"),
		Entry(nil, "https://[fc00::1]:6443", "blocked"),
		Entry(nil, "https://[fd12:3456:789a::1]:6443", "blocked"),
		Entry(nil, "https://[fec0::1]:6443", "blocked"),
		Entry(nil, "https://[fe80::1]:6443", "blocked"),
		Entry(nil, "https://[fe80::a00:27ff:fe4e:66a1]:6443", "blocked"),
		// Zone IDs must be percent-encoded as %25 in URLs; Go rejects bare "%eth0".
		Entry(nil, "https://[fe80::1%25eth0]:6443", "blocked"),
		Entry(nil, "https://168.63.129.16/", "blocked"),
		Entry(nil, "https://168.63.129.16:80/", "blocked"),
		Entry(nil, "https://[fd00:ec2::254]/", "blocked"),
		Entry(nil, "https://[fd00:ec2::254]:80/", "blocked"),
		Entry(nil, "https://metadata/", "blocked"),
		Entry(nil, "https://METADATA/", "blocked"),
		Entry(nil, "https://metadata.google.internal/", "blocked"),
		Entry(nil, "https://Metadata.Google.Internal:80/", "blocked"),
		// Hub kubernetes Service DNS (exact + suffix)
		Entry(nil, "https://kubernetes", "blocked"),
		Entry(nil, "https://kubernetes.default", "blocked"),
		Entry(nil, "https://kubernetes.default.svc", "blocked"),
		Entry(nil, "https://kubernetes.default.svc.cluster.local", "blocked"),
		Entry(nil, "https://kubernetes.default.svc:443", "blocked"),
		Entry(nil, "https://KUBERNETES.DEFAULT.SVC", "blocked"),
		Entry(nil, "https://kubernetes.default.svc.cluster.local.", "blocked"),
		Entry(nil, "https://my-svc.default.svc", "hub in-cluster"),
		Entry(nil, "https://foo.bar.svc.cluster.local", "hub in-cluster"),
		Entry(nil, "https://something.cluster.local", "hub in-cluster"),
		Entry(nil, "https://vela-core-cluster-gateway.vela-system.svc", "hub in-cluster"),
		Entry(nil, "https://vela-core-cluster-gateway.vela-system.svc.cluster.local:9443", "hub in-cluster"),
		Entry(nil, "https://headless.ns.svc:443", "hub in-cluster"),
		// Scheme smuggling / odd forms that still resolve to blocked hosts
		Entry(nil, "https://169.254.169.254#fragment", "blocked"),
		Entry(nil, "https://127.0.0.1:6443/version", "blocked"),
		Entry(nil, "https://kubernetes.default.svc/api", "blocked"),
	)

	Context("when a hostname resolves into a blocked range (DNS rebinding)", func() {
		var orig func(context.Context, string) ([]net.IP, error)

		BeforeEach(func() {
			orig = lookupIPs
			lookupIPs = func(_ context.Context, host string) ([]net.IP, error) {
				switch host {
				case "169.254.169.254.nip.io", "imds.example":
					return []net.IP{net.ParseIP("169.254.169.254")}, nil
				case "loopback.example":
					return []net.IP{net.ParseIP("127.0.0.1")}, nil
				case "unspecified.example":
					return []net.IP{net.ParseIP("0.0.0.0")}, nil
				default:
					return []net.IP{net.ParseIP("203.0.113.10")}, nil
				}
			}
		})

		AfterEach(func() {
			lookupIPs = orig
		})

		DescribeTable("denies", func(ep, want string) {
			err := ValidateSpokeEndpoint(ep)
			Expect(err).To(HaveOccurred(), "ValidateSpokeEndpoint(%q) = nil, want error containing %q", ep, want)
			Expect(strings.ToLower(err.Error())).To(ContainSubstring(strings.ToLower(want)))
		},
			EntryDescription("%q: %q"),
			Entry(nil, "https://169.254.169.254.nip.io/", "blocked"),
			Entry(nil, "https://imds.example:443/", "blocked"),
			Entry(nil, "https://loopback.example:6443", "blocked"),
			Entry(nil, "https://unspecified.example/", "unspecified"),
		)
	})

	DescribeTable("allows addresses just outside the blocked CIDRs", func(ep string) {
		Expect(ValidateSpokeEndpoint(ep)).To(Succeed(), "boundary allow %q", ep)
	},
		EntryDescription("%q"),
		Entry(nil, "https://126.255.255.255:6443"), // below 127/8
		Entry(nil, "https://128.0.0.1:6443"),       // above 127/8
		Entry(nil, "https://169.253.255.255:6443"), // below 169.254/16
		Entry(nil, "https://169.255.0.1:6443"),     // above 169.254/16
		Entry(nil, "https://168.63.129.15:6443"),   // next to Azure IMDS
		Entry(nil, "https://168.63.129.17:6443"),
	)

	Context("with DenyPrivateEndpoints set", func() {
		var prev bool

		BeforeEach(func() {
			prev = DenyPrivateEndpoints
			DenyPrivateEndpoints = true
		})

		AfterEach(func() {
			DenyPrivateEndpoints = prev
		})

		DescribeTable("denies private ranges", func(ep string) {
			err := ValidateSpokeEndpoint(ep)
			Expect(err).To(HaveOccurred(), "DenyPrivateEndpoints=true ValidateSpokeEndpoint(%q) = nil, want error", ep)
			Expect(err.Error()).To(ContainSubstring("private range"))
		},
			EntryDescription("%q"),
			Entry(nil, "https://10.0.0.1:6443"),
			Entry(nil, "https://172.16.5.1:6443"),
			Entry(nil, "https://192.168.1.10:6443"),
			Entry(nil, "https://100.64.0.1:6443"),
		)

		It("still allows a public endpoint", func() {
			Expect(ValidateSpokeEndpoint("https://8.8.8.8:6443")).To(Succeed(), "public endpoint refused under deny-private")
		})
	})

	DescribeTable("allows https and refuses http for the same host", func(host string) {
		httpsEP := "https://" + host
		httpEP := "http://" + host
		Expect(ValidateSpokeEndpoint(httpsEP)).To(Succeed(), "https allow %q", httpsEP)
		err := ValidateSpokeEndpoint(httpEP)
		Expect(err).To(HaveOccurred(), "http deny %q: want error", httpEP)
		Expect(err.Error()).To(ContainSubstring("https"), "http deny %q: want https mention", httpEP)
	},
		EntryDescription("%q"),
		Entry(nil, "172.27.0.2:6443"),
		Entry(nil, "ABCDEF123.gr7.us-west-2.eks.amazonaws.com"),
		Entry(nil, "api.example.com:6443"),
		Entry(nil, "10.0.0.1:6443"),
	)

	DescribeTable("denies blocked hosts over https", func(host string) {
		ep := "https://" + host
		Expect(ValidateSpokeEndpoint(ep)).NotTo(Succeed(), "blocked host %q: want error", ep)
	},
		EntryDescription("%q"),
		Entry(nil, "169.254.169.254"),
		Entry(nil, "127.0.0.1:6443"),
		Entry(nil, "kubernetes.default.svc"),
		Entry(nil, "localhost:6443"),
		Entry(nil, "0.0.0.0:6443"),
	)

	It("quotes the endpoint and says not permitted in its error", func() {
		ep := "https://169.254.169.254/latest/meta-data/"
		err := ValidateSpokeEndpoint(ep)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(ep), "error should quote the endpoint for operator debugging")
		Expect(err.Error()).To(ContainSubstring("not permitted"))
	})
})

var _ = Describe("ValidateSpokeProxyURL error text", func() {
	It("does not echo the password of a malformed, refused or not permitted proxy-url", func() {
		for _, proxy := range []string{
			"http://admin:s3cret@proxy.example.com:bad-port",
			"ftp://admin:s3cret@proxy.example.com:3128",
			"http://admin:s3cret@127.0.0.1:3128",
			"http://admin:s3cret@kubernetes.default.svc:3128",
		} {
			err := ValidateSpokeProxyURL(proxy)
			Expect(err).To(HaveOccurred(), proxy)
			Expect(err.Error()).NotTo(ContainSubstring("s3cret"), proxy)
		}
	})

	It("still accepts an authenticating proxy", func() {
		Expect(ValidateSpokeProxyURL("http://admin:s3cret@203.0.113.7:3128")).To(Succeed())
	})
})

var _ = Describe("ValidateSpokeEndpoint error text", func() {
	It("does not echo userinfo from a malformed or credential-bearing endpoint", func() {
		for _, ep := range []string{
			"https://admin:s3cret@api.example.com:6443",
			"https://admin:s3cret@api.example.com:bad-port",
		} {
			err := ValidateSpokeEndpoint(ep)
			Expect(err).To(HaveOccurred(), ep)
			Expect(err.Error()).NotTo(ContainSubstring("s3cret"), ep)
		}
	})
})

var _ = Describe("ValidateSpokeProxyURL", func() {
	Context("when a hostname resolves into a blocked range (DNS rebinding)", func() {
		var orig func(context.Context, string) ([]net.IP, error)

		BeforeEach(func() {
			orig = lookupIPs
			lookupIPs = func(_ context.Context, host string) ([]net.IP, error) {
				switch host {
				case "imds.example":
					return []net.IP{net.ParseIP("169.254.169.254")}, nil
				case "loopback.example":
					return []net.IP{net.ParseIP("127.0.0.1")}, nil
				default:
					return []net.IP{net.ParseIP("203.0.113.10")}, nil
				}
			}
		})

		AfterEach(func() {
			lookupIPs = orig
		})

		DescribeTable("denies", func(proxy, want string) {
			err := ValidateSpokeProxyURL(proxy)
			Expect(err).To(HaveOccurred(), "ValidateSpokeProxyURL(%q) = nil, want error containing %q", proxy, want)
			Expect(strings.ToLower(err.Error())).To(ContainSubstring(want))
		},
			EntryDescription("%q: %q"),
			Entry(nil, "http://imds.example:8080", "blocked"),
			Entry(nil, "http://loopback.example:8080", "blocked"),
		)
	})

	DescribeTable("allows", func(proxy string) {
		Expect(ValidateSpokeProxyURL(proxy)).To(Succeed(), "ValidateSpokeProxyURL(%q), want nil", proxy)
	},
		EntryDescription("%q"),
		Entry(nil, ""),
		Entry(nil, "http://10.0.0.1:8080"),
		Entry(nil, "https://10.0.0.1:8443"),
		Entry(nil, "http://192.168.1.10:3128"),
		Entry(nil, "http://172.16.0.1:8080"),
		Entry(nil, "http://proxy.example.com:8080"),
		Entry(nil, "https://proxy.corp.example:443"),
	)

	DescribeTable("denies", func(proxy, want string) {
		err := ValidateSpokeProxyURL(proxy)
		Expect(err).To(HaveOccurred(), "ValidateSpokeProxyURL(%q) = nil, want error containing %q", proxy, want)
		Expect(strings.ToLower(err.Error())).To(ContainSubstring(strings.ToLower(want)))
	},
		EntryDescription("%q: %q"),
		Entry(nil, "ftp://10.0.0.1:8080", "http or https"),
		Entry(nil, "http://", "no host"),
		Entry(nil, "http://127.0.0.1:8080", "blocked"),
		Entry(nil, "http://localhost:8080", "loopback"),
		Entry(nil, "http://169.254.169.254/", "blocked"),
		Entry(nil, "http://[fd00:ec2::254]/", "blocked"),
		Entry(nil, "http://168.63.129.16/", "blocked"),
		Entry(nil, "http://kubernetes.default.svc", "hub-internal"),
		Entry(nil, "http://squid.vela-system.svc.cluster.local:3128", "hub in-cluster"),
		Entry(nil, "http://0.0.0.0:8080", "unspecified"),
	)

	Context("with DenyPrivateEndpoints set", func() {
		var (
			prev bool
			orig func(context.Context, string) ([]net.IP, error)
		)

		BeforeEach(func() {
			prev = DenyPrivateEndpoints
			DenyPrivateEndpoints = true
			orig = lookupIPs
			lookupIPs = func(_ context.Context, host string) ([]net.IP, error) {
				if host == "squid.corp.example" {
					return []net.IP{net.ParseIP("10.20.0.5")}, nil
				}
				return []net.IP{net.ParseIP("203.0.113.10")}, nil
			}
		})

		AfterEach(func() {
			DenyPrivateEndpoints = prev
			lookupIPs = orig
		})

		DescribeTable("denies a proxy in a private range, like the endpoint", func(proxy string) {
			err := ValidateSpokeProxyURL(proxy)
			Expect(err).To(HaveOccurred(), "DenyPrivateEndpoints=true ValidateSpokeProxyURL(%q) = nil, want error", proxy)
			Expect(err.Error()).To(ContainSubstring("private range"))
		},
			EntryDescription("%q"),
			Entry(nil, "http://10.0.0.1:8080"),
			Entry(nil, "http://172.16.0.1:8080"),
			Entry(nil, "https://192.168.1.10:3128"),
			Entry(nil, "http://100.64.0.1:3128"),
			Entry(nil, "http://squid.corp.example:3128"),
		)

		It("still allows a public proxy", func() {
			Expect(ValidateSpokeProxyURL("http://proxy.example.com:8080")).To(Succeed())
		})
	})
})

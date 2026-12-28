package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Client metadata documents", Label("unit", "oauth"), func() {
	var (
		ctx      context.Context
		server   *httptest.Server
		requests atomic.Int32
		serve    http.HandlerFunc
		resolver *ClientResolver
	)

	BeforeEach(func() {
		ctx = context.Background()
		requests.Store(0)
		server = httptest.NewTLSServer(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				serve(w, r)
			},
		))
		DeferCleanup(server.Close)
		resolver = NewClientResolver(server.Client())
	})

	// document serves a valid document for the id it returns, with changes laid
	// over it: a nil value removes the field.
	document := func(changes map[string]any) string {
		id := server.URL + "/client.json"
		doc := map[string]any{
			"client_id":     id,
			"client_name":   "Example",
			"redirect_uris": []string{"https://app.example/callback"},
		}
		for k, v := range changes {
			if v == nil {
				delete(doc, k)
				continue
			}
			doc[k] = v
		}
		serve = func(w http.ResponseWriter, _ *http.Request) {
			defer GinkgoRecover()
			Expect(json.NewEncoder(w).Encode(doc)).To(Succeed())
		}
		return id
	}

	Describe("the documents of real clients", func() {
		fixture := func(name string) Client {
			GinkgoHelper()
			raw, err := os.ReadFile(filepath.Join("testdata", name+".json"))
			Expect(err).NotTo(HaveOccurred())
			var doc clientDocument
			Expect(json.Unmarshal(raw, &doc)).To(Succeed())
			client, err := doc.client(doc.ClientID)
			Expect(err).NotTo(HaveOccurred())
			return client
		}

		It("accepts ChatGPT's, which lists none second", func() {
			c := fixture("chatgpt")
			Expect(c.Name).To(Equal("ChatGPT"))
			Expect(c.Host).To(Equal("chatgpt.com"))
			Expect(c.LoopbackOnly()).To(BeFalse())
			Expect(c.AllowsRedirect(
				"https://chatgpt.com/connector_platform_oauth_redirect",
			)).To(BeTrue())
		})

		It("accepts Claude's", func() {
			c := fixture("claude")
			Expect(c.Host).To(Equal("claude.ai"))
			Expect(c.LoopbackOnly()).To(BeFalse())
			Expect(c.AllowsRedirect("https://claude.ai/api/mcp/auth_callback")).
				To(BeTrue())
			Expect(c.AllowsRedirect("https://claude.ai/api/mcp/auth_callback/x")).
				To(BeFalse())
			Expect(c.AllowsRedirect("https://claude.ai:8443/api/mcp/auth_callback")).
				To(BeFalse())
		})

		It("accepts Claude Code's on any loopback port", func() {
			c := fixture("claude-code")
			Expect(c.LoopbackOnly()).To(BeTrue())
			for _, uri := range []string{
				"http://localhost:53123/callback",
				"http://127.0.0.1:53123/callback",
				"http://localhost/callback",
			} {
				Expect(c.AllowsRedirect(uri)).To(BeTrue(), uri)
			}
			for _, uri := range []string{
				"https://localhost:53123/callback",
				"http://localhost:53123/other",
				"http://localhost:53123/callback?next=x",
				"http://user@localhost:53123/callback",
				"http://localhost.evil.example:53123/callback",
				"http://192.168.1.10:53123/callback",
				"",
			} {
				Expect(c.AllowsRedirect(uri)).To(BeFalse(), uri)
			}
		})
	})

	It("reads who the client is from its document", func() {
		id := document(map[string]any{
			"client_name": strings.Repeat("é", 150),
		})
		c, err := resolver.Resolve(ctx, id)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.ID).To(Equal(id))
		Expect(c.Host).To(Equal(server.Listener.Addr().String()))
		Expect(c.Name).To(Equal(strings.Repeat("é", 100)))
		Expect(c.RedirectURIs).To(ConsistOf("https://app.example/callback"))
	})

	DescribeTable("the token endpoint auth method",
		func(changes map[string]any, accepted bool) {
			_, err := resolver.Resolve(ctx, document(changes))
			if accepted {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ErrInvalidClient))
			}
		},
		Entry("none", map[string]any{
			"token_endpoint_auth_method": "none",
		}, true),
		Entry("neither field", nil, true),
		Entry("none among the supported ones", map[string]any{
			"token_endpoint_auth_method": "private_key_jwt",
			"token_endpoint_auth_methods_supported": []string{
				"private_key_jwt",
				"none",
			},
		}, true),
		Entry("private_key_jwt alone", map[string]any{
			"token_endpoint_auth_method": "private_key_jwt",
		}, false),
		Entry("no none among the supported ones", map[string]any{
			"token_endpoint_auth_methods_supported": []string{"private_key_jwt"},
		}, false),
	)

	DescribeTable(
		"a client id that is not one",
		func(id string) {
			serve = func(http.ResponseWriter, *http.Request) {}
			id = strings.ReplaceAll(id, "HOST", server.Listener.Addr().String())
			_, err := parseClientID(id)
			Expect(err).To(MatchError(ErrInvalidClient))
			_, err = resolver.Resolve(ctx, id)
			Expect(err).To(MatchError(ErrInvalidClient))
			Expect(requests.Load()).To(BeZero())
		},
		Entry("empty", ""),
		Entry("not a URL", "my-client"),
		Entry("plain http", "http://HOST/client.json"),
		Entry("a fragment", "https://HOST/client.json#me"),
		Entry("an empty fragment", "https://HOST/client.json#"),
		Entry("userinfo", "https://claude.ai@HOST/client.json"),
		Entry("no path", "https://HOST"),
		Entry("the root path", "https://HOST/"),
		Entry(
			"a host that only looks like another",
			"https://cl\u0430ude.ai/client",
		),
	)

	Describe("a document that is not the client's", func() {
		refused := func(id string) {
			GinkgoHelper()
			_, err := resolver.Resolve(ctx, id)
			Expect(err).To(MatchError(ErrInvalidClient))
			Expect(requests.Load()).To(BeEquivalentTo(1))
		}

		It("refuses one naming another client", func() {
			refused(document(map[string]any{
				"client_id": "https://claude.ai/oauth/mcp-oauth-client-metadata",
			}))
		})

		It("refuses one over 5 KiB", func() {
			refused(document(map[string]any{
				"client_uri": strings.Repeat("x", 6<<10),
			}))
		})

		It("follows no redirect", func() {
			id := document(nil)
			valid := serve
			serve = func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/moved.json" {
					valid(w, r)
					return
				}
				w.Header().Set("Location", "/moved.json")
				w.WriteHeader(http.StatusFound)
				valid(w, r)
			}
			refused(id)
		})

		It("refuses one with no redirect it could be sent to", func() {
			refused(document(map[string]any{
				"redirect_uris": []string{
					"javascript:alert(document.domain)//",
					"data:text/html,x",
					"http://app.example/callback",
					"https://app.example/callback#x",
					"https://chatgpt.c\u043em/callback",
					"/callback",
				},
			}))
		})
	})

	It("keeps only the redirects it can send a browser to", func() {
		c, err := resolver.Resolve(ctx, document(map[string]any{
			"redirect_uris": []string{
				"javascript:alert(document.domain)//",
				"http://localhost/callback",
			},
		}))
		Expect(err).NotTo(HaveOccurred())
		Expect(c.RedirectURIs).To(ConsistOf("http://localhost/callback"))
		Expect(c.LoopbackOnly()).To(BeTrue())
	})

	Describe("the cache", func() {
		It("asks once, then again after ten minutes", func() {
			id := document(nil)
			for range 2 {
				_, err := resolver.Resolve(ctx, id)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(requests.Load()).To(BeEquivalentTo(1))

			entry := resolver.cache[id]
			entry.fetchedAt = time.Now().Add(-11 * time.Minute)
			resolver.cache[id] = entry
			_, err := resolver.Resolve(ctx, id)
			Expect(err).NotTo(HaveOccurred())
			Expect(requests.Load()).To(BeEquivalentTo(2))
		})

		It("remembers no refusal", func() {
			id := document(map[string]any{"client_id": "https://other.example/x"})
			_, err := resolver.Resolve(ctx, id)
			Expect(err).To(MatchError(ErrInvalidClient))
			document(nil)
			_, err = resolver.Resolve(ctx, id)
			Expect(err).NotTo(HaveOccurred())
		})

		It("holds 256 clients, dropping the oldest", func() {
			for i := range 256 {
				resolver.cache[fmt.Sprint(i)] = cachedClient{
					fetchedAt: time.Now().Add(-time.Duration(i) * time.Second),
				}
			}
			id := document(nil)
			_, err := resolver.Resolve(ctx, id)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolver.cache).To(HaveLen(256))
			Expect(resolver.cache).To(HaveKey(id))
			Expect(resolver.cache).NotTo(HaveKey("255"))
			Expect(resolver.cache).To(HaveKey("254"))
		})
	})

	Describe("the guarded client", func() {
		DescribeTable("never connects to an address on this side of the internet",
			func(host string) {
				serve = func(http.ResponseWriter, *http.Request) {}
				var connections atomic.Int32
				local := httptest.NewUnstartedServer(serve)
				local.Config.ConnState = func(_ net.Conn, s http.ConnState) {
					if s == http.StateNew {
						connections.Add(1)
					}
				}
				local.StartTLS()
				DeferCleanup(local.Close)
				_, port, err := net.SplitHostPort(local.Listener.Addr().String())
				Expect(err).NotTo(HaveOccurred())

				_, err = NewClientResolver(GuardedHTTPClient()).
					Resolve(ctx, "https://"+net.JoinHostPort(host, port)+"/client.json")
				Expect(err).To(MatchError(ErrInvalidClient))
				Expect(err).To(MatchError(errInternalAddress))
				Consistently(connections.Load, "50ms").Should(BeZero())
			},
			Entry("by address", "127.0.0.1"),
			Entry("by a name resolving to one", "localhost"),
		)

		DescribeTable("the addresses it dials",
			func(address string, allowed bool) {
				err := refuseInternalDial(
					"tcp",
					net.JoinHostPort(address, "443"),
					nil,
				)
				if allowed {
					Expect(err).NotTo(HaveOccurred())
				} else {
					Expect(err).To(MatchError(errInternalAddress))
				}
			},
			Entry("public IPv4", "160.79.104.10", true),
			Entry("public IPv6", "2606:4700::1111", true),
			Entry("loopback", "127.0.0.53", false),
			Entry("IPv6 loopback", "::1", false),
			Entry("IPv4 loopback written as IPv6", "::ffff:127.0.0.1", false),
			Entry("10/8", "10.1.2.3", false),
			Entry("172.16/12", "172.16.0.1", false),
			Entry("192.168/16", "192.168.1.10", false),
			Entry("a private IPv4 written as IPv6", "::ffff:192.168.1.10", false),
			Entry("IPv6 unique local", "fd00::1", false),
			Entry("a tailnet", "100.100.100.100", false),
			Entry("the metadata service", "169.254.169.254", false),
			Entry("IPv6 link-local", "fe80::1%eth0", false),
			Entry("unspecified", "0.0.0.0", false),
			Entry("IPv6 unspecified", "::", false),
			Entry("multicast", "224.0.0.1", false),
			Entry("broadcast", "255.255.255.255", false),
		)
	})
})

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// discovered stands in for an OIDC manager whose Init reached only the
// providers it names.
type discovered map[string]bool

func (discovered) Init(context.Context, string) {}

func (d discovered) Get(id string) (*auth.OIDCProvider, bool) {
	if !d[id] {
		return nil, false
	}
	return &auth.OIDCProvider{ID: id}, true
}

var _ = Describe("authConfig", Label("unit", "server"), func() {
	provider := func(key, id, label string) map[string]any {
		return map[string]any{
			key: id, "label": label, "issuer": "https://" + id + ".example",
			"client_id": "c", "client_secret": "s",
		}
	}

	providers := func(oidc auth.OIDCManager) []providerInfo {
		GinkgoHelper()
		configtest.Setup(map[string]any{"auth": map[string]any{
			"oidc": []any{
				provider("id", "up", "Up"),
				provider("name", "down", ""),
				provider("name", "legacy", ""),
			},
		}})
		rr := httptest.NewRecorder()
		New(
			Deps{OIDC: oidc},
		).authConfig(rr, httptest.NewRequest(http.MethodGet, "/auth/config", nil))
		Expect(rr.Code).To(Equal(http.StatusOK))
		var body authConfigResponse
		Expect(json.Unmarshal(rr.Body.Bytes(), &body)).To(Succeed())
		return body.Providers
	}

	It("lists only the providers whose discovery succeeded", func() {
		Expect(providers(discovered{"up": true})).
			To(Equal([]providerInfo{{ID: "up", Label: "Up"}}))
	})

	It("labels a provider without a label by its ID", func() {
		Expect(providers(discovered{"legacy": true})).
			To(Equal([]providerInfo{{ID: "legacy", Label: "legacy"}}))
	})

	It("lists none without an OIDC manager", func() {
		Expect(providers(nil)).To(BeEmpty())
	})
})

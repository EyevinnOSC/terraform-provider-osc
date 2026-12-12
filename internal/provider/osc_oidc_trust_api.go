package provider

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	osaasclient "github.com/EyevinnOSC/client-go"
)

// OIDC trusts (ADR-0075) are managed through token-service's /trusts routes, which are
// authenticated like /tokens: with the personal access token (x-pat-jwt). The contract is
// the merged code of Eyevinn/osaas-token-service src/api_trusts.ts, src/trusts/validate.ts
// and src/trusts/store.ts (osaas-token-service#216), read at its main, not client-ts.

// The reason token-service gives in a 404 for a trust that does not exist. A 404 with any
// other reason, such as the routes being off, does not mean the trust is gone.
const reasonTrustNotFound = "trust_not_found"

// oidcTrustRecord is a trust as POST, GET, PATCH and PUT /trusts/{id}/policy answer it.
type oidcTrustRecord struct {
	ID            string            `json:"id"`
	TenantID      string            `json:"tenantId"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Issuer        string            `json:"issuer"`
	Audience      string            `json:"audience"`
	Subject       string            `json:"subject"`
	ClaimChecks   map[string]string `json:"claimChecks"`
	Policy        json.RawMessage   `json:"policy"`
	PolicyVersion int64             `json:"policyVersion"`
	MaxTTLSeconds int64             `json:"maxTtlSeconds"`
	Status        string            `json:"status"`
	CreatedBy     string            `json:"createdBy"`
	CreatedAt     string            `json:"createdAt"`
	UpdatedAt     string            `json:"updatedAt"`
}

// oidcTrustPage is the answer to GET /trusts. Next is the id to pass as `after`.
type oidcTrustPage struct {
	Items []oidcTrustRecord `json:"items"`
	Next  string            `json:"next"`
}

func createOIDCTrust(ctx *osaasclient.Context, body map[string]interface{}) (*oidcTrustRecord, error) {
	var out oidcTrustRecord
	if err := tokenDo(ctx, http.MethodPost, tokenURL(ctx, "/trusts"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func getOIDCTrust(ctx *osaasclient.Context, id string) (*oidcTrustRecord, error) {
	var out oidcTrustRecord
	if err := tokenDo(ctx, http.MethodGet, tokenURL(ctx, "/trusts/%s", id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// findOIDCTrustByName pages through GET /trusts: there is no lookup by name. Names are
// unique in a workspace. It returns nil when no trust has the name.
func findOIDCTrustByName(ctx *osaasclient.Context, name string) (*oidcTrustRecord, error) {
	after := ""
	for {
		q := url.Values{"limit": {strconv.Itoa(200)}}
		if after != "" {
			q.Set("after", after)
		}
		var page oidcTrustPage
		if err := tokenDo(ctx, http.MethodGet, tokenURL(ctx, "/trusts")+"?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for i := range page.Items {
			if page.Items[i].Name == name {
				return &page.Items[i], nil
			}
		}
		if page.Next == "" || page.Next == after {
			return nil, nil
		}
		after = page.Next
	}
}

// patchOIDCTrust changes name, description or status. issuer, audience, subject and
// claimChecks are immutable and the API refuses them with 400 immutable_field.
func patchOIDCTrust(ctx *osaasclient.Context, id string, fields map[string]interface{}) (*oidcTrustRecord, error) {
	var out oidcTrustRecord
	if err := tokenDo(ctx, http.MethodPatch, tokenURL(ctx, "/trusts/%s", id), fields, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// replaceOIDCTrustPolicy replaces the policy if the stored policyVersion is still
// expectedVersion; the API answers 409 policy_version_mismatch when it is not.
func replaceOIDCTrustPolicy(ctx *osaasclient.Context, id string, policy json.RawMessage, expectedVersion int64) (*oidcTrustRecord, error) {
	body := map[string]interface{}{"policy": policy, "expectedVersion": expectedVersion}
	var out oidcTrustRecord
	if err := tokenDo(ctx, http.MethodPut, tokenURL(ctx, "/trusts/%s/policy", id), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// deleteOIDCTrust answers 204. The platform disables the trust and revokes the tokens it
// minted first; a 503 revocation_unavailable leaves it disabled and is safe to retry.
func deleteOIDCTrust(ctx *osaasclient.Context, id string) error {
	return tokenDo(ctx, http.MethodDelete, tokenURL(ctx, "/trusts/%s", id), nil, nil)
}

func isTrustNotFound(err error) bool { return hasTokenReason(err, reasonTrustNotFound) }

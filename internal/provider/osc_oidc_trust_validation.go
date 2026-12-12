package provider

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
)

// These checks mirror osaas-token-service src/trusts/validate.ts so that a configuration the
// platform would refuse fails at plan time. The platform stays the authority: it is asked
// again on every write, and a rule added there is not known here until the provider follows.
const (
	oidcMaxName        = 100
	oidcMaxDescription = 500
	oidcMaxIssuer      = 2048
	oidcMaxAudience    = 512
	oidcMaxSubject     = 512
	oidcMaxClaimValue  = 512
	oidcMaxClaimChecks = 5
	oidcMinTTL         = 60
	oidcMaxTTL         = 3600
)

// oidcClaimCheckKeys are the claims a trust may check by equality.
var oidcClaimCheckKeys = []string{"environment", "workflow_ref", "job_workflow_ref", "repository_owner", "repository", "ref"}

func validateOIDCName(v string) error {
	if len(v) < 1 || len(v) > oidcMaxName {
		return fmt.Errorf("name must be 1 to %d characters", oidcMaxName)
	}
	return nil
}

func validateOIDCDescription(v string) error {
	if len(v) < 1 || len(v) > oidcMaxDescription {
		return fmt.Errorf("description must be 1 to %d characters", oidcMaxDescription)
	}
	return nil
}

func validateOIDCAudience(v string) error {
	if len(v) < 1 || len(v) > oidcMaxAudience {
		return fmt.Errorf("audience must be 1 to %d characters", oidcMaxAudience)
	}
	return nil
}

// normalizeOIDCIssuer returns the form the platform stores: https, lower-case host, no
// default port, no trailing slash. It refuses what the platform refuses: another scheme, a
// query, a fragment, userinfo, and an IP address as host.
func normalizeOIDCIssuer(v string) (string, error) {
	if v == "" || len(v) > oidcMaxIssuer {
		return "", fmt.Errorf("issuer must be an https URL of at most %d characters", oidcMaxIssuer)
	}
	if strings.ContainsAny(v, "?#") {
		return "", fmt.Errorf("issuer must have no query or fragment")
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("issuer must be an https URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("issuer must use https")
	}
	if u.User != nil {
		return "", fmt.Errorf("issuer must have no userinfo")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || net.ParseIP(host) != nil || strings.HasPrefix(u.Host, "[") {
		return "", fmt.Errorf("issuer host must not be an IP address")
	}
	if p := u.Port(); p != "" && p != "443" {
		host += ":" + p
	}
	return strings.TrimRight("https://"+host+u.EscapedPath(), "/"), nil
}

// validateOIDCSubject accepts an exact string or a pattern with one `*` after a non-empty
// prefix. A bare `*` or a leading `*` is refused.
func validateOIDCSubject(v string) error {
	if len(v) < 1 || len(v) > oidcMaxSubject {
		return fmt.Errorf("subject must be 1 to %d characters", oidcMaxSubject)
	}
	if strings.Count(v, "*") > 1 {
		return fmt.Errorf("subject may have only one wildcard (*)")
	}
	if strings.HasPrefix(v, "*") {
		return fmt.Errorf("subject wildcard (*) needs a non-empty prefix; a bare * is not allowed")
	}
	return nil
}

func validateOIDCClaimChecks(m map[string]string) error {
	if len(m) > oidcMaxClaimChecks {
		return fmt.Errorf("claim_checks may have at most %d keys", oidcMaxClaimChecks)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		allowed := false
		for _, a := range oidcClaimCheckKeys {
			allowed = allowed || a == k
		}
		if !allowed {
			return fmt.Errorf("claim_checks key %q is not allowed; use one of %v", k, oidcClaimCheckKeys)
		}
		if len(m[k]) < 1 || len(m[k]) > oidcMaxClaimValue {
			return fmt.Errorf("claim_checks value for %q must be 1 to %d characters", k, oidcMaxClaimValue)
		}
	}
	return nil
}

func validateOIDCMaxTTL(v int64) error {
	if v < oidcMinTTL || v > oidcMaxTTL {
		return fmt.Errorf("max_ttl_seconds must be between %d and %d, got %d", oidcMinTTL, oidcMaxTTL, v)
	}
	return nil
}

// validateOIDCPolicy checks that the policy is a JSON object and that no statement grants
// `tokens:create` by name or through `tokens:*`: a trust's one-hour token could otherwise
// mint a 90-day token that disabling the trust does not revoke (ADR-0075, default D3). The
// platform checks the rest of the policy and expands every other pattern.
func validateOIDCPolicy(raw string) error {
	var p struct {
		Statements []struct {
			Actions []string `json:"actions"`
		} `json:"statements"`
	}
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj == nil {
		return fmt.Errorf("the policy must be a JSON object, for example `jsonencode({version = 1, statements = [...]})`")
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil
	}
	for _, st := range p.Statements {
		for _, a := range st.Actions {
			if a == "tokens:create" || a == "tokens:*" {
				return fmt.Errorf("a trust policy must not grant tokens:create (found %q)", a)
			}
		}
	}
	return nil
}

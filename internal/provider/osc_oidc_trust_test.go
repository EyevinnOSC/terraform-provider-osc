package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	osaasclient "github.com/EyevinnOSC/client-go"
)

const (
	trustPolicyV1 = `{"version":1,"statements":[{"actions":["myapps:read"],"resources":["myapps/*"]}]}`
	trustPolicyV2 = `{"version":1,"statements":[{"actions":["myapps:read","myapps:deploy"],"resources":["myapps/*"]}]}`
	// The same value as trustPolicyV1, with other formatting and key order.
	trustPolicyV1Spaced = `{
  "statements": [ { "resources": ["myapps/*"], "actions": ["myapps:read"] } ],
  "version": 1
}`
)

// fakeTrusts is a token-service that keeps trusts in memory and answers as
// osaas-token-service's /trusts routes do (src/api_trusts.ts): 201 on create, 409
// duplicate_name, 404 trust_not_found, 409 policy_version_mismatch on a stale
// expectedVersion, 400 immutable_field, 204 on delete.
type fakeTrusts struct {
	mu     sync.Mutex
	trusts map[string]map[string]interface{}
	nextID int
}

func (f *fakeTrusts) answer(r seenRequest, w http.ResponseWriter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.trusts == nil {
		f.trusts = map[string]map[string]interface{}{}
	}
	notFound := func() { reply(w, 404, `{"reason":"trust_not_found"}`) }
	send := func(status int, rec map[string]interface{}) {
		b, _ := json.Marshal(rec)
		reply(w, status, string(b))
	}
	parts := strings.Split(strings.Trim(r.Path, "/"), "/")
	switch {
	case r.Method == "POST" && r.Path == "/trusts":
		for _, t := range f.trusts {
			if t["name"] == r.Body["name"] {
				reply(w, 409, `{"reason":"duplicate_name"}`)
				return
			}
		}
		f.nextID++
		id := "trust-" + string(rune('0'+f.nextID))
		issuer, _ := normalizeOIDCIssuer(r.Body["issuer"].(string))
		rec := map[string]interface{}{
			"id": id, "tenantId": "acme", "name": r.Body["name"], "description": r.Body["description"],
			"issuer": issuer, "audience": r.Body["audience"], "subject": r.Body["subject"],
			"policy": r.Body["policy"], "policyVersion": 1, "maxTtlSeconds": 3600, "status": "active",
			"createdBy": "u1", "createdAt": "2026-12-12T10:00:00.000Z", "updatedAt": "2026-12-12T10:00:00.000Z",
		}
		if v, ok := r.Body["claimChecks"]; ok {
			rec["claimChecks"] = v
		}
		if v, ok := r.Body["maxTtlSeconds"]; ok {
			rec["maxTtlSeconds"] = v
		}
		f.trusts[id] = rec
		send(201, rec)
	case r.Method == "GET" && len(parts) == 1:
		ids := make([]string, 0, len(f.trusts))
		for id := range f.trusts {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		items := []map[string]interface{}{}
		for _, id := range ids {
			items = append(items, f.trusts[id])
		}
		b, _ := json.Marshal(map[string]interface{}{"items": items, "scope": "tenant"})
		reply(w, 200, string(b))
	case len(parts) >= 2 && parts[0] == "trusts":
		rec, ok := f.trusts[parts[1]]
		if !ok {
			notFound()
			return
		}
		switch {
		case r.Method == "GET" && len(parts) == 2:
			send(200, rec)
		case r.Method == "PATCH" && len(parts) == 2:
			for _, k := range []string{"issuer", "audience", "subject", "claimChecks"} {
				if _, bad := r.Body[k]; bad {
					reply(w, 400, `{"reason":"immutable_field"}`)
					return
				}
			}
			for k, v := range r.Body {
				rec[k] = v
			}
			send(200, rec)
		case r.Method == "PUT" && len(parts) == 3 && parts[2] == "policy":
			if r.Body["expectedVersion"] != float64(rec["policyVersion"].(int)) {
				reply(w, 409, `{"reason":"policy_version_mismatch"}`)
				return
			}
			rec["policy"] = r.Body["policy"]
			rec["policyVersion"] = rec["policyVersion"].(int) + 1
			send(200, rec)
		case r.Method == "DELETE" && len(parts) == 2:
			delete(f.trusts, parts[1])
			reply(w, 204, ``)
		default:
			reply(w, 500, `{"reason":"unexpected"}`)
		}
	default:
		reply(w, 500, `{"reason":"unexpected"}`)
	}
}

func (f *fakeTrusts) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.trusts, id)
}

func trustSchemaForTest() schema.Schema {
	var sr resource.SchemaResponse
	(&OIDCTrustResource{}).Schema(context.Background(), resource.SchemaRequest{}, &sr)
	return sr.Schema
}

func nullTrustModel() OIDCTrustResourceModel {
	return OIDCTrustResourceModel{
		ID: types.StringNull(), Name: types.StringNull(), Description: types.StringNull(), Issuer: types.StringNull(),
		Audience: types.StringNull(), Subject: types.StringNull(), ClaimChecks: types.MapNull(types.StringType),
		Policy: types.StringNull(), MaxTTLSeconds: types.Int64Null(), Status: types.StringNull(),
		PolicyVersion: types.Int64Null(), CreatedBy: types.StringNull(),
	}
}

// trustConfig is a valid configuration: what the user wrote, with nothing computed.
func trustConfig() OIDCTrustResourceModel {
	m := nullTrustModel()
	m.Name, m.Description = types.StringValue("encore-deploy-ci"), types.StringValue("CI deploy for encore-deploy")
	m.Issuer = types.StringValue("https://token.actions.githubusercontent.com")
	m.Audience = types.StringValue("https://app.osaas.io")
	m.Subject = types.StringValue("repo:AcmeCorp/encore-deploy:ref:refs/heads/main")
	m.Policy = types.StringValue(trustPolicyV1)
	return m
}

// trustCreatePlan is the plan for a new trust: the defaults are filled in, the computed
// attributes are unknown.
func trustCreatePlan() OIDCTrustResourceModel {
	m := trustConfig()
	m.ID, m.PolicyVersion, m.CreatedBy = types.StringUnknown(), types.Int64Unknown(), types.StringUnknown()
	m.MaxTTLSeconds, m.Status = types.Int64Value(3600), types.StringValue("active")
	return m
}

func trustRawOf(t *testing.T, m OIDCTrustResourceModel) tftypes.Value {
	t.Helper()
	sch := trustSchemaForTest()
	s := tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil)}
	if d := s.Set(context.Background(), &m); d.HasError() {
		t.Fatal(d)
	}
	return s.Raw
}

func trustEmptyState() tfsdk.State {
	sch := trustSchemaForTest()
	return tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil)}
}

func trustStateWith(t *testing.T, m OIDCTrustResourceModel) tfsdk.State {
	return tfsdk.State{Schema: trustSchemaForTest(), Raw: trustRawOf(t, m)}
}

func trustPlanWith(t *testing.T, m OIDCTrustResourceModel) tfsdk.Plan {
	return tfsdk.Plan{Schema: trustSchemaForTest(), Raw: trustRawOf(t, m)}
}

func trustModelOf(t *testing.T, s tfsdk.State) OIDCTrustResourceModel {
	t.Helper()
	var m OIDCTrustResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatal(d)
	}
	return m
}

func trustCreate(t *testing.T, ctx *osaasclient.Context, plan OIDCTrustResourceModel) *resource.CreateResponse {
	resp := &resource.CreateResponse{State: trustEmptyState()}
	(&OIDCTrustResource{osaasContext: ctx}).Create(context.Background(), resource.CreateRequest{Plan: trustPlanWith(t, plan)}, resp)
	return resp
}

func trustUpdate(t *testing.T, ctx *osaasclient.Context, state, plan OIDCTrustResourceModel) *resource.UpdateResponse {
	resp := &resource.UpdateResponse{State: trustStateWith(t, state)}
	(&OIDCTrustResource{osaasContext: ctx}).Update(context.Background(),
		resource.UpdateRequest{Plan: trustPlanWith(t, plan), State: trustStateWith(t, state)}, resp)
	return resp
}

func trustRead(t *testing.T, ctx *osaasclient.Context, state OIDCTrustResourceModel) *resource.ReadResponse {
	resp := &resource.ReadResponse{State: trustStateWith(t, state)}
	(&OIDCTrustResource{osaasContext: ctx}).Read(context.Background(), resource.ReadRequest{State: trustStateWith(t, state)}, resp)
	return resp
}

func trustDelete(t *testing.T, ctx *osaasclient.Context, state OIDCTrustResourceModel) *resource.DeleteResponse {
	resp := &resource.DeleteResponse{}
	(&OIDCTrustResource{osaasContext: ctx}).Delete(context.Background(), resource.DeleteRequest{State: trustStateWith(t, state)}, resp)
	return resp
}

func mustOK(t *testing.T, step string, d interface{ HasError() bool }) {
	t.Helper()
	if d.HasError() {
		t.Fatalf("%s: %v", step, d)
	}
}

func lastRequest(fake *tokenFake) seenRequest {
	r := fake.requests()
	return r[len(r)-1]
}

func TestOIDCTrustRegistered(t *testing.T) {
	foundResource, foundData := false, false
	for _, f := range RegisteredResources {
		var mr resource.MetadataResponse
		f().Metadata(context.Background(), resource.MetadataRequest{ProviderTypeName: "osc"}, &mr)
		foundResource = foundResource || mr.TypeName == "osc_oidc_trust"
	}
	for _, f := range RegisteredDataSources {
		var mr datasource.MetadataResponse
		f().Metadata(context.Background(), datasource.MetadataRequest{ProviderTypeName: "osc"}, &mr)
		foundData = foundData || mr.TypeName == "osc_oidc_trust"
	}
	if !foundResource || !foundData {
		t.Fatalf("osc_oidc_trust must be registered as resource (%v) and data source (%v)", foundResource, foundData)
	}
	sch := trustSchemaForTest()
	if d := sch.ValidateImplementation(context.Background()); d.HasError() {
		t.Fatal(d)
	}
	var dr datasource.SchemaResponse
	(&OIDCTrustDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &dr)
	if d := dr.Schema.ValidateImplementation(context.Background()); d.HasError() {
		t.Fatal(d)
	}
}

// TestOIDCTrustLifecycle runs one trust through create, read, update, policy change,
// disable, enable and delete against a fake token-service that behaves as /trusts does.
func TestOIDCTrustLifecycle(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	fake, ctx := serveTokens(t, fakeSrv.answer)

	// Create: one POST, the policy sent as JSON, the claim checks sent as an object.
	plan := trustCreatePlan()
	plan.ClaimChecks = types.MapValueMust(types.StringType, map[string]attr.Value{"environment": types.StringValue("production")})
	resp := trustCreate(t, ctx, plan)
	mustOK(t, "create", resp.Diagnostics)
	reqs := fake.requests()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].Path != "/trusts" {
		t.Fatalf("create must be one POST /trusts, got %+v", reqs)
	}
	body := reqs[0].Body
	if body["name"] != "encore-deploy-ci" || body["description"] != "CI deploy for encore-deploy" ||
		body["issuer"] != "https://token.actions.githubusercontent.com" || body["audience"] != "https://app.osaas.io" ||
		body["subject"] != "repo:AcmeCorp/encore-deploy:ref:refs/heads/main" || body["maxTtlSeconds"] != float64(3600) {
		t.Errorf("create body: %+v", body)
	}
	if p, _ := json.Marshal(body["policy"]); !sameJSON(p, []byte(trustPolicyV1)) {
		t.Errorf("policy sent: %s", p)
	}
	if cc, _ := body["claimChecks"].(map[string]interface{}); cc["environment"] != "production" {
		t.Errorf("claimChecks sent: %+v", body["claimChecks"])
	}
	if _, ok := body["status"]; ok {
		t.Error("a trust is created active: status must not be sent")
	}
	state := trustModelOf(t, resp.State)
	if state.ID.ValueString() != "trust-1" || state.PolicyVersion.ValueInt64() != 1 || state.CreatedBy.ValueString() != "u1" ||
		state.Status.ValueString() != "active" || state.MaxTTLSeconds.ValueInt64() != 3600 || state.ClaimChecks.Elements()["environment"].(types.String).ValueString() != "production" {
		t.Errorf("state after create: %+v", state)
	}

	// Read: nothing changed on the platform, nothing changes in the state.
	rr := trustRead(t, ctx, state)
	mustOK(t, "read", rr.Diagnostics)
	if got := trustModelOf(t, rr.State); !got.Policy.Equal(state.Policy) || !got.Issuer.Equal(state.Issuer) || !got.ClaimChecks.Equal(state.ClaimChecks) {
		t.Errorf("read changed the state: %+v", got)
	}

	// Update name and description: one PATCH with the changed fields only.
	before := len(fake.requests())
	next := state
	next.Name, next.Description = types.StringValue("encore-deploy-ci-2"), types.StringValue("renamed")
	ur := trustUpdate(t, ctx, state, next)
	mustOK(t, "rename", ur.Diagnostics)
	if reqs := fake.requests()[before:]; len(reqs) != 1 || reqs[0].Method != "PATCH" || reqs[0].Path != "/trusts/trust-1" ||
		len(reqs[0].Body) != 2 || reqs[0].Body["name"] != "encore-deploy-ci-2" || reqs[0].Body["description"] != "renamed" {
		t.Fatalf("rename must be one PATCH with name and description, got %+v", reqs)
	}
	state = trustModelOf(t, ur.State)
	if state.Name.ValueString() != "encore-deploy-ci-2" {
		t.Errorf("state after rename: %+v", state)
	}

	// A policy that means the same sends nothing.
	before = len(fake.requests())
	same := state
	same.Policy = types.StringValue(trustPolicyV1Spaced)
	ur = trustUpdate(t, ctx, state, same)
	mustOK(t, "same policy", ur.Diagnostics)
	if n := len(fake.requests()) - before; n != 0 {
		t.Errorf("a policy that means the same must send nothing, sent %d requests", n)
	}
	state = trustModelOf(t, ur.State)

	// Policy change: one PUT with expectedVersion, version raised, no PATCH.
	before = len(fake.requests())
	changed := state
	changed.Policy = types.StringValue(trustPolicyV2)
	ur = trustUpdate(t, ctx, state, changed)
	mustOK(t, "policy change", ur.Diagnostics)
	reqs = fake.requests()[before:]
	if len(reqs) != 1 || reqs[0].Method != "PUT" || reqs[0].Path != "/trusts/trust-1/policy" || reqs[0].Body["expectedVersion"] != float64(1) {
		t.Fatalf("policy change must be one PUT with expectedVersion 1, got %+v", reqs)
	}
	state = trustModelOf(t, ur.State)
	if state.PolicyVersion.ValueInt64() != 2 || state.Policy.ValueString() != trustPolicyV2 {
		t.Errorf("state after policy change: %+v", state)
	}

	// Disable, then enable: one PATCH with only the status each time.
	for _, status := range []string{"disabled", "active"} {
		before = len(fake.requests())
		toggled := state
		toggled.Status = types.StringValue(status)
		ur = trustUpdate(t, ctx, state, toggled)
		mustOK(t, status, ur.Diagnostics)
		reqs = fake.requests()[before:]
		if len(reqs) != 1 || reqs[0].Method != "PATCH" || len(reqs[0].Body) != 1 || reqs[0].Body["status"] != status {
			t.Fatalf("%s must be one PATCH with the status only, got %+v", status, reqs)
		}
		state = trustModelOf(t, ur.State)
		if state.Status.ValueString() != status {
			t.Errorf("state after %s: %+v", status, state)
		}
	}

	// Delete: one DELETE, and the trust is gone from the fake.
	before = len(fake.requests())
	mustOK(t, "delete", trustDelete(t, ctx, state).Diagnostics)
	if reqs := fake.requests()[before:]; len(reqs) != 1 || reqs[0].Method != "DELETE" || reqs[0].Path != "/trusts/trust-1" {
		t.Fatalf("delete must be one DELETE /trusts/trust-1, got %+v", reqs)
	}
	if len(fakeSrv.trusts) != 0 {
		t.Errorf("trust still on the platform: %+v", fakeSrv.trusts)
	}
	// A trust that is already gone is a successful delete.
	mustOK(t, "delete again", trustDelete(t, ctx, state).Diagnostics)
}

func TestOIDCTrustCreateDisabledIsCreateThenPatch(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	fake, ctx := serveTokens(t, fakeSrv.answer)
	plan := trustCreatePlan()
	plan.Status = types.StringValue("disabled")
	resp := trustCreate(t, ctx, plan)
	mustOK(t, "create disabled", resp.Diagnostics)
	reqs := fake.requests()
	if len(reqs) != 2 || reqs[0].Method != "POST" || reqs[1].Method != "PATCH" || reqs[1].Body["status"] != "disabled" {
		t.Fatalf("want POST then PATCH status=disabled, got %+v", reqs)
	}
	if got := trustModelOf(t, resp.State); got.Status.ValueString() != "disabled" || got.ID.ValueString() == "" {
		t.Errorf("state: %+v", got)
	}
}

// If the disable fails after the create, the trust exists: it is kept in the state with the
// status it really has, so Terraform marks it tainted instead of leaving it unmanaged.
func TestOIDCTrustCreateDisabledFailureKeepsTheTrustInState(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	_, ctx := serveTokens(t, func(r seenRequest, w http.ResponseWriter) {
		if r.Method == "PATCH" {
			reply(w, 503, `{"reason":"revocation_unavailable"}`)
			return
		}
		fakeSrv.answer(r, w)
	})
	plan := trustCreatePlan()
	plan.Status = types.StringValue("disabled")
	resp := trustCreate(t, ctx, plan)
	if !resp.Diagnostics.HasError() {
		t.Fatal("a failed disable must be an error")
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("the trust was created and must stay in the state")
	}
	if got := trustModelOf(t, resp.State); got.Status.ValueString() != "active" || got.ID.ValueString() == "" {
		t.Errorf("state must show what the platform has: %+v", got)
	}
}

// The platform lower-cases the issuer host and drops a trailing slash. The configured text
// stays in the state, so the plan after the apply is empty.
func TestOIDCTrustIssuerSpellingIsKept(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	_, ctx := serveTokens(t, fakeSrv.answer)
	plan := trustCreatePlan()
	plan.Issuer = types.StringValue("https://Token.Actions.GitHubusercontent.com/")
	resp := trustCreate(t, ctx, plan)
	mustOK(t, "create", resp.Diagnostics)
	state := trustModelOf(t, resp.State)
	if state.Issuer.ValueString() != "https://Token.Actions.GitHubusercontent.com/" {
		t.Errorf("issuer after create: %q", state.Issuer.ValueString())
	}
	rr := trustRead(t, ctx, state)
	mustOK(t, "read", rr.Diagnostics)
	if got := trustModelOf(t, rr.State); got.Issuer.ValueString() != "https://Token.Actions.GitHubusercontent.com/" {
		t.Errorf("issuer after read: %q", got.Issuer.ValueString())
	}
	// Drift: a different issuer on the platform is shown.
	other := state
	other.Issuer = types.StringValue("https://gitlab.com")
	rr = trustRead(t, ctx, other)
	mustOK(t, "read other", rr.Diagnostics)
	if got := trustModelOf(t, rr.State); got.Issuer.ValueString() != "https://token.actions.githubusercontent.com" {
		t.Errorf("issuer drift not shown: %q", got.Issuer.ValueString())
	}
}

func TestOIDCTrustPolicyDriftAndConflict(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	fake, ctx := serveTokens(t, fakeSrv.answer)
	resp := trustCreate(t, ctx, trustCreatePlan())
	mustOK(t, "create", resp.Diagnostics)
	state := trustModelOf(t, resp.State)

	// The policy changed outside Terraform: a read shows it and the version.
	fakeSrv.mu.Lock()
	var p interface{}
	_ = json.Unmarshal([]byte(trustPolicyV2), &p)
	fakeSrv.trusts["trust-1"]["policy"], fakeSrv.trusts["trust-1"]["policyVersion"] = p, 2
	fakeSrv.mu.Unlock()
	rr := trustRead(t, ctx, state)
	mustOK(t, "read", rr.Diagnostics)
	drifted := trustModelOf(t, rr.State)
	if drifted.PolicyVersion.ValueInt64() != 2 || !sameJSON([]byte(drifted.Policy.ValueString()), []byte(trustPolicyV2)) {
		t.Errorf("drift not shown: %+v", drifted)
	}

	// Applying with a stale version: one PUT, a 409, an error that asks for a new plan, and
	// nothing else sent.
	before := len(fake.requests())
	stale := state // still version 1
	want := stale
	want.Policy = types.StringValue(`{"version":1,"statements":[{"actions":["myapps:*"],"resources":["myapps/*"]}]}`)
	ur := trustUpdate(t, ctx, stale, want)
	if !ur.Diagnostics.HasError() || !strings.Contains(ur.Diagnostics.Errors()[0].Summary(), "changed outside Terraform") {
		t.Fatalf("a stale policy version must be refused: %v", ur.Diagnostics)
	}
	if n := len(fake.requests()) - before; n != 1 {
		t.Errorf("want exactly the PUT, sent %d requests", n)
	}
}

func TestOIDCTrustDriftRemovedOutsideTerraform(t *testing.T) {
	fastReads(t)
	fakeSrv := &fakeTrusts{}
	_, ctx := serveTokens(t, fakeSrv.answer)
	resp := trustCreate(t, ctx, trustCreatePlan())
	mustOK(t, "create", resp.Diagnostics)
	state := trustModelOf(t, resp.State)

	fakeSrv.remove("trust-1")
	rr := trustRead(t, ctx, state)
	if rr.Diagnostics.HasError() || !rr.State.Raw.IsNull() {
		t.Fatalf("a trust removed outside Terraform must leave the state: %v", rr.Diagnostics)
	}
}

func TestOIDCTrustReadErrorsKeepTheState(t *testing.T) {
	fastReads(t)
	body := `{"reason":"not found"}`
	_, ctx := serveTokens(t, func(r seenRequest, w http.ResponseWriter) { reply(w, 404, body) })
	state := trustCreatePlan()
	state.ID = types.StringValue("trust-1")
	state.PolicyVersion, state.CreatedBy = types.Int64Value(1), types.StringValue("u1")
	// A 404 for the route (the API is off) is not the trust being gone.
	if rr := trustRead(t, ctx, state); !rr.Diagnostics.HasError() || rr.State.Raw.IsNull() {
		t.Fatalf("a route that is off must keep the state: %v", rr.Diagnostics)
	}
	// Only the exact reason is gone, and a transient one is not enough.
	body = `{"reason":"trust_not_found"}`
	if rr := trustRead(t, ctx, state); rr.Diagnostics.HasError() || !rr.State.Raw.IsNull() {
		t.Fatalf("trust_not_found must remove the trust: %v", rr.Diagnostics)
	}
}

func TestOIDCTrustCreateErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"routes off", 404, `{"reason":"not found"}`, "not enabled"},
		{"duplicate", 409, `{"reason":"duplicate_name"}`, "already exists"},
		{"not a manager", 403, `{"reason":"owner_or_admin_required"}`, "Owner or Admin"},
		{"unknown outcome", 502, `{}`, "outcome"},
		{"refused", 400, `{"reason":"invalid_policy"}`, "Failed to create"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake, ctx := serveTokens(t, func(r seenRequest, w http.ResponseWriter) { reply(w, c.status, c.body) })
			resp := trustCreate(t, ctx, trustCreatePlan())
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary()+resp.Diagnostics.Errors()[0].Detail(), c.want) {
				t.Fatalf("want an error mentioning %q: %v", c.want, resp.Diagnostics)
			}
			if !resp.State.Raw.IsNull() {
				t.Error("nothing may be in the state after a failed create")
			}
			if n := len(fake.requests()); n != 1 {
				t.Errorf("create must never be repeated, sent %d requests", n)
			}
		})
	}
}

func TestOIDCTrustDeleteFailureIsAnError(t *testing.T) {
	_, ctx := serveTokens(t, func(r seenRequest, w http.ResponseWriter) { reply(w, 503, `{"reason":"revocation_unavailable"}`) })
	state := trustCreatePlan()
	state.ID = types.StringValue("trust-1")
	if resp := trustDelete(t, ctx, state); !resp.Diagnostics.HasError() {
		t.Fatal("a delete that could not revoke the minted tokens must be an error, so it is retried")
	}
}

func TestOIDCTrustImport(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	_, ctx := serveTokens(t, fakeSrv.answer)
	plan := trustCreatePlan()
	plan.ClaimChecks = types.MapValueMust(types.StringType, map[string]attr.Value{"repository_owner": types.StringValue("AcmeCorp")})
	mustOK(t, "create", trustCreate(t, ctx, plan).Diagnostics)

	imp := &resource.ImportStateResponse{State: trustEmptyState()}
	(&OIDCTrustResource{osaasContext: ctx}).ImportState(context.Background(), resource.ImportStateRequest{ID: "trust-1"}, imp)
	mustOK(t, "import", imp.Diagnostics)
	got := trustModelOf(t, imp.State)
	if got.ID.ValueString() != "trust-1" || got.Name.ValueString() != "encore-deploy-ci" ||
		got.Issuer.ValueString() != "https://token.actions.githubusercontent.com" || got.Audience.ValueString() != "https://app.osaas.io" ||
		got.Subject.ValueString() != "repo:AcmeCorp/encore-deploy:ref:refs/heads/main" ||
		!sameJSON([]byte(got.Policy.ValueString()), []byte(trustPolicyV1)) || got.PolicyVersion.ValueInt64() != 1 ||
		got.Status.ValueString() != "active" || got.MaxTTLSeconds.ValueInt64() != 3600 ||
		got.ClaimChecks.Elements()["repository_owner"].(types.String).ValueString() != "AcmeCorp" {
		t.Errorf("imported state: %+v", got)
	}

	// An import of an unknown id says so.
	imp = &resource.ImportStateResponse{State: trustEmptyState()}
	(&OIDCTrustResource{osaasContext: ctx}).ImportState(context.Background(), resource.ImportStateRequest{ID: "nope"}, imp)
	if !imp.Diagnostics.HasError() || !strings.Contains(imp.Diagnostics.Errors()[0].Summary(), "not found") {
		t.Fatalf("unknown id: %v", imp.Diagnostics)
	}
}

func trustValidate(t *testing.T, mutate func(m *OIDCTrustResourceModel)) (errs []string) {
	m := trustConfig()
	mutate(&m)
	resp := &resource.ValidateConfigResponse{}
	(&OIDCTrustResource{}).ValidateConfig(context.Background(),
		resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: trustSchemaForTest(), Raw: trustRawOf(t, m)}}, resp)
	for _, d := range resp.Diagnostics.Errors() {
		errs = append(errs, d.Summary())
	}
	return errs
}

func claims(kv ...string) types.Map {
	m := map[string]attr.Value{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = types.StringValue(kv[i+1])
	}
	return types.MapValueMust(types.StringType, m)
}

// TestOIDCTrustValidateConfig has, for every rule, a rejected case and the accepted case at
// its edge, so a rule cannot turn into a blanket refusal unnoticed.
func TestOIDCTrustValidateConfig(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	cases := []struct {
		name    string
		mutate  func(m *OIDCTrustResourceModel)
		wantErr string // empty: must be accepted
	}{
		{"valid configuration", func(m *OIDCTrustResourceModel) {}, ""},

		{"issuer https", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://gitlab.com") }, ""},
		{"issuer https with path and port", func(m *OIDCTrustResourceModel) {
			m.Issuer = types.StringValue("https://login.example.com:8443/realms/acme")
		}, ""},
		{"issuer upper case host and trailing slash", func(m *OIDCTrustResourceModel) {
			m.Issuer = types.StringValue("https://Token.Example.COM/")
		}, ""},
		{"issuer http", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("http://gitlab.com") }, "Invalid issuer"},
		{"issuer not a URL", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("gitlab.com") }, "Invalid issuer"},
		{"issuer IPv4", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://10.0.0.1") }, "Invalid issuer"},
		{"issuer IPv6", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://[::1]/") }, "Invalid issuer"},
		{"issuer query", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://gitlab.com?a=b") }, "Invalid issuer"},
		{"issuer fragment", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://gitlab.com#x") }, "Invalid issuer"},
		{"issuer userinfo", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://u:p@gitlab.com") }, "Invalid issuer"},
		{"issuer not known yet", func(m *OIDCTrustResourceModel) { m.Issuer = types.StringUnknown() }, ""},

		{"subject exact", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("repo:a/b:ref:refs/heads/main") }, ""},
		{"subject one trailing wildcard", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("repo:a/b:*") }, ""},
		{"subject one wildcard in the middle", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("repo:a/b:*:main") }, ""},
		{"subject 512 characters", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue(long(512)) }, ""},
		{"subject bare wildcard", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("*") }, "Invalid subject"},
		{"subject leading wildcard", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("*:main") }, "Invalid subject"},
		{"subject two wildcards", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("repo:*:ref:*") }, "Invalid subject"},
		{"subject empty", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("") }, "Invalid subject"},
		{"subject 513 characters", func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue(long(513)) }, "Invalid subject"},

		{"max_ttl lower edge", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(60) }, ""},
		{"max_ttl upper edge", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(3600) }, ""},
		{"max_ttl in between", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(900) }, ""},
		{"max_ttl omitted", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Null() }, ""},
		{"max_ttl 59", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(59) }, "Invalid lifetime"},
		{"max_ttl 3601", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(3601) }, "Invalid lifetime"},
		{"max_ttl 0", func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(0) }, "Invalid lifetime"},

		{"name 100 characters", func(m *OIDCTrustResourceModel) { m.Name = types.StringValue(long(100)) }, ""},
		{"name 101 characters", func(m *OIDCTrustResourceModel) { m.Name = types.StringValue(long(101)) }, "Invalid name"},
		{"name empty", func(m *OIDCTrustResourceModel) { m.Name = types.StringValue("") }, "Invalid name"},
		{"description 500 characters", func(m *OIDCTrustResourceModel) { m.Description = types.StringValue(long(500)) }, ""},
		{"description 501 characters", func(m *OIDCTrustResourceModel) { m.Description = types.StringValue(long(501)) }, "Invalid description"},
		{"description empty", func(m *OIDCTrustResourceModel) { m.Description = types.StringValue("") }, "Invalid description"},
		{"audience 512 characters", func(m *OIDCTrustResourceModel) { m.Audience = types.StringValue(long(512)) }, ""},
		{"audience empty", func(m *OIDCTrustResourceModel) { m.Audience = types.StringValue("") }, "Invalid audience"},

		{"claim_checks allowed keys", func(m *OIDCTrustResourceModel) {
			m.ClaimChecks = claims("environment", "production", "workflow_ref", "a/b/.github/workflows/c.yml@refs/heads/main",
				"job_workflow_ref", "x", "repository_owner", "AcmeCorp", "repository", "AcmeCorp/encore")
		}, ""},
		{"claim_checks empty map", func(m *OIDCTrustResourceModel) { m.ClaimChecks = claims() }, ""},
		{"claim_checks unknown key", func(m *OIDCTrustResourceModel) { m.ClaimChecks = claims("actor", "bob") }, "Invalid claim checks"},
		{"claim_checks empty value", func(m *OIDCTrustResourceModel) { m.ClaimChecks = claims("environment", "") }, "Invalid claim checks"},
		{"claim_checks six keys", func(m *OIDCTrustResourceModel) {
			m.ClaimChecks = claims("environment", "a", "workflow_ref", "a", "job_workflow_ref", "a", "repository_owner", "a", "repository", "a", "ref", "a")
		}, "Invalid claim checks"},

		{"policy object", func(m *OIDCTrustResourceModel) { m.Policy = types.StringValue(trustPolicyV2) }, ""},
		{"policy with other actions", func(m *OIDCTrustResourceModel) {
			m.Policy = types.StringValue(`{"version":1,"statements":[{"actions":["tokens:read","tokens:update","deploy:*"],"resources":["*"]}]}`)
		}, ""},
		{"policy not known yet", func(m *OIDCTrustResourceModel) { m.Policy = types.StringUnknown() }, ""},
		{"policy not JSON", func(m *OIDCTrustResourceModel) { m.Policy = types.StringValue("allow all") }, "Invalid policy"},
		{"policy not an object", func(m *OIDCTrustResourceModel) { m.Policy = types.StringValue("[]") }, "Invalid policy"},
		{"policy grants tokens:create", func(m *OIDCTrustResourceModel) {
			m.Policy = types.StringValue(`{"version":1,"statements":[{"actions":["tokens:create"],"resources":["*"]}]}`)
		}, "Invalid policy"},
		{"policy grants tokens:*", func(m *OIDCTrustResourceModel) {
			m.Policy = types.StringValue(`{"version":1,"statements":[{"actions":["myapps:read","tokens:*"],"resources":["*"]}]}`)
		}, "Invalid policy"},

		{"status disabled", func(m *OIDCTrustResourceModel) { m.Status = types.StringValue("disabled") }, ""},
		{"status active", func(m *OIDCTrustResourceModel) { m.Status = types.StringValue("active") }, ""},
		{"status other", func(m *OIDCTrustResourceModel) { m.Status = types.StringValue("paused") }, "Invalid status"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			errs := trustValidate(t, c.mutate)
			switch {
			case c.wantErr == "" && len(errs) != 0:
				t.Errorf("must be accepted, got %v", errs)
			case c.wantErr != "" && (len(errs) == 0 || errs[0] != c.wantErr):
				t.Errorf("want %q, got %v", c.wantErr, errs)
			}
		})
	}
}

func TestOIDCTrustIssuerNormalization(t *testing.T) {
	for in, want := range map[string]string{
		"https://token.actions.githubusercontent.com":  "https://token.actions.githubusercontent.com",
		"https://Token.Actions.GitHubusercontent.com/": "https://token.actions.githubusercontent.com",
		"https://example.com:443/realm//":              "https://example.com/realm",
		"https://example.com:8443/realms/acme/":        "https://example.com:8443/realms/acme",
		"HTTPS://EXAMPLE.com":                          "https://example.com",
		"https://gitlab.com/":                          "https://gitlab.com",
	} {
		got, err := normalizeOIDCIssuer(in)
		if err != nil || got != want {
			t.Errorf("%q: want %q, got %q (%v)", in, want, got, err)
		}
	}
}

// requiresReplace runs the plan modifiers of an attribute, whatever its type, and reports
// whether they replace the resource.
func requiresReplace(t *testing.T, attr string, st, pl OIDCTrustResourceModel) bool {
	t.Helper()
	sch := trustSchemaForTest()
	a := sch.Attributes[attr]
	stateRaw, planRaw := trustStateWith(t, st), trustPlanWith(t, pl)
	switch v := a.(type) {
	case schema.StringAttribute:
		var stv, plv types.String
		stateRaw.GetAttribute(context.Background(), path.Root(attr), &stv)
		planRaw.GetAttribute(context.Background(), path.Root(attr), &plv)
		resp := &planmodifier.StringResponse{PlanValue: plv}
		for _, m := range v.PlanModifiers {
			m.PlanModifyString(context.Background(), planmodifier.StringRequest{Path: path.Root(attr), Plan: planRaw, State: stateRaw,
				StateValue: stv, PlanValue: plv, ConfigValue: plv}, resp)
		}
		return resp.RequiresReplace
	case schema.Int64Attribute:
		var stv, plv types.Int64
		stateRaw.GetAttribute(context.Background(), path.Root(attr), &stv)
		planRaw.GetAttribute(context.Background(), path.Root(attr), &plv)
		resp := &planmodifier.Int64Response{PlanValue: plv}
		for _, m := range v.PlanModifiers {
			m.PlanModifyInt64(context.Background(), planmodifier.Int64Request{Path: path.Root(attr), Plan: planRaw, State: stateRaw,
				StateValue: stv, PlanValue: plv, ConfigValue: plv}, resp)
		}
		return resp.RequiresReplace
	case schema.MapAttribute:
		var stv, plv types.Map
		stateRaw.GetAttribute(context.Background(), path.Root(attr), &stv)
		planRaw.GetAttribute(context.Background(), path.Root(attr), &plv)
		resp := &planmodifier.MapResponse{PlanValue: plv}
		for _, m := range v.PlanModifiers {
			m.PlanModifyMap(context.Background(), planmodifier.MapRequest{Path: path.Root(attr), Plan: planRaw, State: stateRaw,
				StateValue: stv, PlanValue: plv, ConfigValue: plv}, resp)
		}
		return resp.RequiresReplace
	}
	t.Fatalf("unexpected attribute type for %s", attr)
	return false
}

func existingTrust() OIDCTrustResourceModel {
	m := trustCreatePlan()
	m.ID, m.PolicyVersion, m.CreatedBy = types.StringValue("trust-1"), types.Int64Value(1), types.StringValue("u1")
	m.ClaimChecks = claims("environment", "production")
	return m
}

func TestOIDCTrustPlanReplacement(t *testing.T) {
	// The immutable attributes replace the trust.
	immutable := map[string]func(m *OIDCTrustResourceModel){
		"issuer":          func(m *OIDCTrustResourceModel) { m.Issuer = types.StringValue("https://gitlab.com") },
		"audience":        func(m *OIDCTrustResourceModel) { m.Audience = types.StringValue("https://other") },
		"subject":         func(m *OIDCTrustResourceModel) { m.Subject = types.StringValue("repo:a/b:*") },
		"claim_checks":    func(m *OIDCTrustResourceModel) { m.ClaimChecks = claims("environment", "staging") },
		"max_ttl_seconds": func(m *OIDCTrustResourceModel) { m.MaxTTLSeconds = types.Int64Value(900) },
	}
	for attr, change := range immutable {
		pl := existingTrust()
		change(&pl)
		if !requiresReplace(t, attr, existingTrust(), pl) {
			t.Errorf("changing %s must replace the trust", attr)
		}
		// Passing path: the same value does not.
		if requiresReplace(t, attr, existingTrust(), existingTrust()) {
			t.Errorf("an unchanged %s must not replace the trust", attr)
		}
	}
	// Passing path: the attributes the platform changes in place never replace the trust.
	inPlace := map[string]func(m *OIDCTrustResourceModel){
		"name":        func(m *OIDCTrustResourceModel) { m.Name = types.StringValue("renamed") },
		"description": func(m *OIDCTrustResourceModel) { m.Description = types.StringValue("other") },
		"status":      func(m *OIDCTrustResourceModel) { m.Status = types.StringValue("disabled") },
		"policy":      func(m *OIDCTrustResourceModel) { m.Policy = types.StringValue(trustPolicyV2) },
	}
	for attr, change := range inPlace {
		pl := existingTrust()
		change(&pl)
		if requiresReplace(t, attr, existingTrust(), pl) {
			t.Errorf("changing %s must be an in-place change", attr)
		}
	}
}

func TestOIDCTrustPolicyVersionPlan(t *testing.T) {
	sch := trustSchemaForTest()
	mods := sch.Attributes["policy_version"].(schema.Int64Attribute).PlanModifiers
	plan := func(policy string) types.Int64 {
		pl := existingTrust()
		pl.Policy = types.StringValue(policy)
		req := planmodifier.Int64Request{Path: path.Root("policy_version"), Plan: trustPlanWith(t, pl), State: trustStateWith(t, existingTrust()),
			StateValue: types.Int64Value(1), PlanValue: types.Int64Unknown()}
		resp := &planmodifier.Int64Response{PlanValue: req.PlanValue}
		for _, m := range mods {
			m.PlanModifyInt64(context.Background(), req, resp)
		}
		return resp.PlanValue
	}
	if v := plan(trustPolicyV1Spaced); v.IsUnknown() || v.ValueInt64() != 1 {
		t.Errorf("same policy, other formatting must keep the version: %v", v)
	}
	if v := plan(trustPolicyV2); !v.IsUnknown() {
		t.Errorf("a changed policy raises the version, known only after the apply: %v", v)
	}
	// A new trust has nothing to keep.
	req := planmodifier.Int64Request{Path: path.Root("policy_version"), Plan: trustPlanWith(t, trustCreatePlan()), State: trustEmptyState(),
		StateValue: types.Int64Null(), PlanValue: types.Int64Unknown()}
	resp := &planmodifier.Int64Response{PlanValue: req.PlanValue}
	for _, m := range mods {
		m.PlanModifyInt64(context.Background(), req, resp)
	}
	if !resp.PlanValue.IsUnknown() {
		t.Errorf("a new trust's version is unknown until created: %v", resp.PlanValue)
	}
}

func TestOIDCTrustDefaults(t *testing.T) {
	sch := trustSchemaForTest()
	if a := sch.Attributes["status"].(schema.StringAttribute); !a.Optional || !a.Computed || a.Default == nil {
		t.Error("status must be optional with a default (active)")
	}
	if a := sch.Attributes["max_ttl_seconds"].(schema.Int64Attribute); !a.Optional || !a.Computed || a.Default == nil {
		t.Error("max_ttl_seconds must be optional with a default (3600)")
	}
	for _, name := range []string{"name", "description", "issuer", "audience", "subject", "policy"} {
		if !sch.Attributes[name].IsRequired() {
			t.Errorf("%s must be required: the platform refuses a trust without it", name)
		}
	}
	for _, name := range []string{"id", "policy_version", "created_by"} {
		if !sch.Attributes[name].IsComputed() || sch.Attributes[name].IsOptional() {
			t.Errorf("%s must be computed only", name)
		}
	}
}

func dataSourceConfig(t *testing.T, id, name types.String) tfsdk.Config {
	var sr datasource.SchemaResponse
	(&OIDCTrustDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &sr)
	m := OIDCTrustDataSourceModel{ID: id, Name: name, Description: types.StringNull(), Issuer: types.StringNull(),
		Audience: types.StringNull(), Subject: types.StringNull(), ClaimChecks: types.MapNull(types.StringType),
		Policy: types.StringNull(), MaxTTLSeconds: types.Int64Null(), Status: types.StringNull(),
		PolicyVersion: types.Int64Null(), CreatedBy: types.StringNull()}
	st := tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(sr.Schema.Type().TerraformType(context.Background()), nil)}
	if d := st.Set(context.Background(), &m); d.HasError() {
		t.Fatal(d)
	}
	return tfsdk.Config{Schema: sr.Schema, Raw: st.Raw}
}

func dataSourceRead(t *testing.T, ctx *osaasclient.Context, id, name types.String) *datasource.ReadResponse {
	cfg := dataSourceConfig(t, id, name)
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: cfg.Schema, Raw: tftypes.NewValue(cfg.Schema.Type().TerraformType(context.Background()), nil)}}
	(&OIDCTrustDataSource{osaasContext: ctx}).Read(context.Background(), datasource.ReadRequest{Config: cfg}, resp)
	return resp
}

func TestOIDCTrustDataSource(t *testing.T) {
	fakeSrv := &fakeTrusts{}
	fake, ctx := serveTokens(t, fakeSrv.answer)
	other := trustCreatePlan()
	other.Name = types.StringValue("another")
	mustOK(t, "create other", trustCreate(t, ctx, other).Diagnostics)
	plan := trustCreatePlan()
	plan.ClaimChecks = claims("environment", "production")
	mustOK(t, "create", trustCreate(t, ctx, plan).Diagnostics)

	check := func(resp *datasource.ReadResponse) {
		t.Helper()
		mustOK(t, "read", resp.Diagnostics)
		var got OIDCTrustDataSourceModel
		mustOK(t, "state", resp.State.Get(context.Background(), &got))
		if got.ID.ValueString() != "trust-2" || got.Name.ValueString() != "encore-deploy-ci" || got.Status.ValueString() != "active" ||
			got.Issuer.ValueString() != "https://token.actions.githubusercontent.com" || got.PolicyVersion.ValueInt64() != 1 ||
			got.MaxTTLSeconds.ValueInt64() != 3600 || got.CreatedBy.ValueString() != "u1" ||
			!sameJSON([]byte(got.Policy.ValueString()), []byte(trustPolicyV1)) ||
			got.ClaimChecks.Elements()["environment"].(types.String).ValueString() != "production" {
			t.Errorf("data source state: %+v", got)
		}
	}
	// By id: one GET of that trust.
	before := len(fake.requests())
	check(dataSourceRead(t, ctx, types.StringValue("trust-2"), types.StringNull()))
	if reqs := fake.requests()[before:]; len(reqs) != 1 || reqs[0].Path != "/trusts/trust-2" {
		t.Errorf("by id must be one GET /trusts/trust-2, got %+v", reqs)
	}
	// By name: the list is searched.
	check(dataSourceRead(t, ctx, types.StringNull(), types.StringValue("encore-deploy-ci")))
	if r := lastRequest(fake); r.Method != "GET" || r.Path != "/trusts" {
		t.Errorf("by name must list /trusts, got %+v", r)
	}

	// Not found, by id and by name.
	if resp := dataSourceRead(t, ctx, types.StringValue("nope"), types.StringNull()); !resp.Diagnostics.HasError() {
		t.Error("an unknown id must be an error")
	}
	if resp := dataSourceRead(t, ctx, types.StringNull(), types.StringValue("nope")); !resp.Diagnostics.HasError() {
		t.Error("an unknown name must be an error")
	}
}

func TestOIDCTrustDataSourceByNameFollowsPages(t *testing.T) {
	_, ctx := serveTokens(t, func(r seenRequest, w http.ResponseWriter) {
		if r.Path != "/trusts" {
			reply(w, 500, `{}`)
			return
		}
		rec := func(id, name string) string {
			return `{"id":"` + id + `","name":"` + name + `","description":"d","issuer":"https://gitlab.com","audience":"a","subject":"s","policy":` +
				trustPolicyV1 + `,"policyVersion":1,"maxTtlSeconds":3600,"status":"active","createdBy":"u1"}`
		}
		// The second page is asked for with the id the first one ended on.
		if r.Method == "GET" {
			reply(w, 200, `{"items":[`+rec("t1", "first")+`],"next":"t1"}`)
		}
	})
	// The fake always answers the same first page, so the search must stop on a repeated
	// cursor instead of looping, and report the name as missing.
	if resp := dataSourceRead(t, ctx, types.StringNull(), types.StringValue("second")); !resp.Diagnostics.HasError() {
		t.Fatal("a name on no page must be an error")
	}
}

func TestOIDCTrustDataSourceValidateConfig(t *testing.T) {
	validate := func(id, name types.String) bool {
		resp := &datasource.ValidateConfigResponse{}
		(&OIDCTrustDataSource{}).ValidateConfig(context.Background(), datasource.ValidateConfigRequest{Config: dataSourceConfig(t, id, name)}, resp)
		return resp.Diagnostics.HasError()
	}
	if validate(types.StringValue("x"), types.StringNull()) || validate(types.StringNull(), types.StringValue("n")) {
		t.Error("exactly one of id and name is accepted")
	}
	if validate(types.StringUnknown(), types.StringNull()) {
		t.Error("an id that is not known yet is accepted")
	}
	if !validate(types.StringValue("x"), types.StringValue("n")) || !validate(types.StringNull(), types.StringNull()) {
		t.Error("both and neither are refused")
	}
}

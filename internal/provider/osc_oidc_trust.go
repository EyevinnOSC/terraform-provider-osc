package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	osaasclient "github.com/EyevinnOSC/client-go"
)

var (
	_ resource.Resource                   = &OIDCTrustResource{}
	_ resource.ResourceWithConfigure      = &OIDCTrustResource{}
	_ resource.ResourceWithImportState    = &OIDCTrustResource{}
	_ resource.ResourceWithValidateConfig = &OIDCTrustResource{}
)

func init() {
	RegisteredResources = append(RegisteredResources, NewOIDCTrustResource)
}

func NewOIDCTrustResource() resource.Resource {
	return &OIDCTrustResource{}
}

// OIDCTrustResource manages an OIDC trust (ADR-0075): the statement that identities issued
// by an OIDC issuer, for a given subject, may exchange their identity token for a short-lived
// fine-grained token with the trust's policy.
type OIDCTrustResource struct {
	osaasContext *osaasclient.Context
}

type OIDCTrustResourceModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	Description   types.String `tfsdk:"description"`
	Issuer        types.String `tfsdk:"issuer"`
	Audience      types.String `tfsdk:"audience"`
	Subject       types.String `tfsdk:"subject"`
	ClaimChecks   types.Map    `tfsdk:"claim_checks"`
	Policy        types.String `tfsdk:"policy"`
	MaxTTLSeconds types.Int64  `tfsdk:"max_ttl_seconds"`
	Status        types.String `tfsdk:"status"`
	PolicyVersion types.Int64  `tfsdk:"policy_version"`
	CreatedBy     types.String `tfsdk:"created_by"`
}

func (r *OIDCTrustResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oidc_trust"
}

func (r *OIDCTrustResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an OIDC trust: the statement that identities issued by an OIDC issuer, for a given " +
			"subject, may exchange their identity token for a short-lived fine-grained access token with the trust's policy " +
			"(workload identity federation, ADR-0075). A CI job such as a GitHub Actions workflow then needs no stored " +
			"secret and nothing to rotate.\n\n" +
			"A trust holds no secret. Its policy is deny by default and may not grant `tokens:create`. " +
			"`issuer`, `audience`, `subject`, `claim_checks` and `max_ttl_seconds` cannot be changed on the platform, so " +
			"changing one replaces the trust. `name`, `description`, `status` and `policy` change in place.\n\n" +
			"Only an Owner or Admin of the workspace can create, change or delete a trust. Disabling or deleting a trust " +
			"also revokes the tokens it has minted. Trusts are not enabled in every environment yet; where they are not, " +
			"creating the resource fails with an error saying so.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The trust id. Use it with `terraform import`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name of the trust, 1 to 100 characters, unique in the workspace. Changed in place.",
			},
			"description": schema.StringAttribute{
				Required:    true,
				Description: "What the trust is for, 1 to 500 characters, for example `CI deploy for release-dashboard`. The platform requires it. Changed in place.",
			},
			"issuer": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Exact URL of the OIDC issuer, `https` only, with no query, fragment or user information, " +
					"and a host name rather than an IP address, for example `https://token.actions.githubusercontent.com`. " +
					"The platform stores it with a lower-case host and no trailing slash. Immutable: changing it replaces the trust.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"audience": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The value the identity token must carry in `aud`. The platform accepts only the audience of " +
					"the workspace that holds the trust, `https://app.osaas.io/workspaces/<workspaceId>`, the same in every " +
					"environment. Immutable: changing it replaces the trust.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"subject": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The `sub` the identity token must carry: an exact value, or a pattern with a single `*` " +
					"after a non-empty prefix, for example `repo:AcmeCorp/encore-deploy:ref:refs/heads/main` or " +
					"`repo:AcmeCorp/encore-deploy:*`. A bare `*`, a leading `*` and more than one `*` are refused. " +
					"Immutable: changing it replaces the trust.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"claim_checks": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Equality checks on other claims of the identity token, at most 5. The keys the platform " +
					"accepts are `environment`, `workflow_ref`, `job_workflow_ref`, `repository_owner`, `repository` and `ref`. " +
					"Immutable: changing it replaces the trust.",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()},
			},
			"policy": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The policy of the tokens the trust mints, as a JSON string, normally `jsonencode(...)`: " +
					"`{\"version\": 1, \"statements\": [{\"actions\": [\"myapps:read\"], \"resources\": [\"myapps/*\"]}]}`. " +
					"It may not grant `tokens:create` or `tokens:*`, and cannot give more permissions than the caller of the " +
					"API has. A change replaces the policy of the same trust in place, guarded by `policy_version`: if the " +
					"policy was changed outside Terraform since it was last read, the apply fails and a new plan is needed. " +
					"A policy that means the same as the stored one, such as one with other formatting, changes nothing on the platform.",
			},
			"max_ttl_seconds": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(oidcMaxTTL),
				MarkdownDescription: "The longest lifetime in seconds of a token minted by the trust, 60 to 3600. Defaults to 3600. " +
					"Immutable: changing it replaces the trust.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"status": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("active"),
				MarkdownDescription: "`active` or `disabled`. A disabled trust refuses new exchanges and the tokens it minted are " +
					"revoked at once; activating it again does not bring them back. Defaults to `active`. Changed in place.",
			},
			"policy_version": schema.Int64Attribute{
				Computed:    true,
				Description: "Version of the stored policy, raised by every policy change.",
				PlanModifiers: []planmodifier.Int64{
					oidcPolicyVersion{},
				},
			},
			"created_by": schema.StringAttribute{
				Computed:      true,
				Description:   "The user who created the trust. An Owner can reassign it outside Terraform.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// oidcPolicyVersion keeps the state value of policy_version while the planned policy means
// what the stored one does, so a plan that cannot change it does not show it as unknown.
type oidcPolicyVersion struct{}

func (oidcPolicyVersion) Description(context.Context) string {
	return "Keeps the state value unless the policy is replaced."
}
func (m oidcPolicyVersion) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}
func (oidcPolicyVersion) PlanModifyInt64(ctx context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.State.Raw.IsNull() || req.StateValue.IsNull() || !resp.PlanValue.IsUnknown() {
		return
	}
	var planned, stored types.String
	if req.Plan.GetAttribute(ctx, path.Root("policy"), &planned).HasError() ||
		req.State.GetAttribute(ctx, path.Root("policy"), &stored).HasError() {
		return
	}
	if planned.IsUnknown() || planned.IsNull() || stored.IsNull() ||
		!sameJSON([]byte(planned.ValueString()), []byte(stored.ValueString())) {
		return
	}
	resp.PlanValue = req.StateValue
}

func (r *OIDCTrustResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.osaasContext = configureContext(req.ProviderData, &resp.Diagnostics)
}

func (r *OIDCTrustResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config OIDCTrustResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	check := func(attr string, v types.String, summary string, fn func(string) error) {
		if v.IsNull() || v.IsUnknown() {
			return
		}
		if err := fn(v.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attr), summary, err.Error())
		}
	}
	check("name", config.Name, "Invalid name", validateOIDCName)
	check("description", config.Description, "Invalid description", validateOIDCDescription)
	check("issuer", config.Issuer, "Invalid issuer", func(s string) error { _, err := normalizeOIDCIssuer(s); return err })
	check("audience", config.Audience, "Invalid audience", validateOIDCAudience)
	check("subject", config.Subject, "Invalid subject", validateOIDCSubject)
	check("policy", config.Policy, "Invalid policy", validateOIDCPolicy)
	if !config.MaxTTLSeconds.IsNull() && !config.MaxTTLSeconds.IsUnknown() {
		if err := validateOIDCMaxTTL(config.MaxTTLSeconds.ValueInt64()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("max_ttl_seconds"), "Invalid lifetime", err.Error())
		}
	}
	if !config.ClaimChecks.IsNull() && !config.ClaimChecks.IsUnknown() {
		checks := map[string]string{}
		complete := true
		for k, v := range config.ClaimChecks.Elements() {
			s, ok := v.(types.String)
			if !ok || s.IsUnknown() || s.IsNull() {
				complete = false
				continue
			}
			checks[k] = s.ValueString()
		}
		// An element that is not known yet is checked when it is.
		if err := validateOIDCClaimChecks(checks); err != nil && (complete || len(checks) > oidcMaxClaimChecks) {
			resp.Diagnostics.AddAttributeError(path.Root("claim_checks"), "Invalid claim checks", err.Error())
		}
	}
	if isSet(config.Status) && config.Status.ValueString() != "active" && config.Status.ValueString() != "disabled" {
		resp.Diagnostics.AddAttributeError(path.Root("status"), "Invalid status",
			fmt.Sprintf("status must be `active` or `disabled`, got %q.", config.Status.ValueString()))
	}
}

// applyOIDCTrust copies what the platform reports into the model. The issuer and the policy
// keep the configured text when it means what the platform stores (it lower-cases the issuer
// host and drops a trailing slash, and stores the policy as parsed JSON), so a plan after an
// apply shows no change; otherwise the stored value is shown as drift.
func applyOIDCTrust(rec *oidcTrustRecord, model *OIDCTrustResourceModel) error {
	policy, err := normalizeJSON(rec.Policy)
	if err != nil {
		return fmt.Errorf("the platform returned a policy that is not valid JSON: %w", err)
	}
	model.ID = types.StringValue(rec.ID)
	model.Name = types.StringValue(rec.Name)
	model.Description = types.StringValue(rec.Description)
	model.Audience = types.StringValue(rec.Audience)
	model.Subject = types.StringValue(rec.Subject)
	model.MaxTTLSeconds = types.Int64Value(rec.MaxTTLSeconds)
	model.Status = types.StringValue(rec.Status)
	model.PolicyVersion = types.Int64Value(rec.PolicyVersion)
	model.CreatedBy = types.StringValue(rec.CreatedBy)

	if model.Issuer.IsNull() || model.Issuer.IsUnknown() || !sameIssuer(model.Issuer.ValueString(), rec.Issuer) {
		model.Issuer = types.StringValue(rec.Issuer)
	}
	if model.Policy.IsNull() || model.Policy.IsUnknown() || !sameJSON([]byte(model.Policy.ValueString()), rec.Policy) {
		model.Policy = types.StringValue(policy)
	}
	switch {
	case len(rec.ClaimChecks) > 0:
		m, diags := types.MapValueFrom(context.Background(), types.StringType, rec.ClaimChecks)
		if diags.HasError() {
			return fmt.Errorf("could not read the claim checks of the trust: %v", diags)
		}
		model.ClaimChecks = m
	case !model.ClaimChecks.IsNull() && !model.ClaimChecks.IsUnknown() && len(model.ClaimChecks.Elements()) == 0:
		// A configured empty map stays an empty map.
	default:
		model.ClaimChecks = types.MapNull(types.StringType)
	}
	return nil
}

// sameIssuer reports whether the configured issuer is what the platform stored.
func sameIssuer(configured, stored string) bool {
	if configured == stored {
		return true
	}
	n, err := normalizeOIDCIssuer(configured)
	return err == nil && n == stored
}

func claimChecksBody(m types.Map) map[string]string {
	out := map[string]string{}
	for k, v := range m.Elements() {
		if s, ok := v.(types.String); ok {
			out[k] = s.ValueString()
		}
	}
	return out
}

func (r *OIDCTrustResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OIDCTrustResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]interface{}{
		"name":        plan.Name.ValueString(),
		"description": plan.Description.ValueString(),
		"issuer":      plan.Issuer.ValueString(),
		"audience":    plan.Audience.ValueString(),
		"subject":     plan.Subject.ValueString(),
		"policy":      json.RawMessage(plan.Policy.ValueString()),
	}
	if !plan.ClaimChecks.IsNull() && !plan.ClaimChecks.IsUnknown() {
		body["claimChecks"] = claimChecksBody(plan.ClaimChecks)
	}
	if !plan.MaxTTLSeconds.IsNull() && !plan.MaxTTLSeconds.IsUnknown() {
		body["maxTtlSeconds"] = plan.MaxTTLSeconds.ValueInt64()
	}

	// One request, never repeated: a repeat after a lost answer would answer 409 duplicate_name.
	rec, err := createOIDCTrust(r.osaasContext, body)
	if err != nil {
		var ae *apiError
		switch {
		case errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound:
			resp.Diagnostics.AddError("OIDC trusts are not enabled in this environment",
				fmt.Sprintf("Creating OIDC trusts is not enabled in the %q environment yet (%s). Nothing was created.",
					r.osaasContext.GetEnvironment(), err.Error()))
		case errors.As(err, &ae) && ae.StatusCode == http.StatusConflict:
			resp.Diagnostics.AddError("A trust with this name already exists",
				fmt.Sprintf("The workspace already has an OIDC trust named %q (%s). Import it with `terraform import` or choose another name.",
					plan.Name.ValueString(), err.Error()))
		case errors.As(err, &ae) && ae.StatusCode == http.StatusForbidden:
			resp.Diagnostics.AddError("Not allowed to create the OIDC trust",
				fmt.Sprintf("%s. Only an Owner or Admin of the workspace can create a trust, and its policy cannot give more "+
					"permissions than the caller has.", err.Error()))
		case isTokenOutcomeUnknown(err):
			resp.Diagnostics.AddError("The outcome of creating the OIDC trust is unknown",
				fmt.Sprintf("The request to create the OIDC trust %q was sent but no answer came back (%s), so it may have been "+
					"created. The request is not repeated. Check with `osc trust list` (or GET /trusts, looking for the name) "+
					"and import or delete the trust if it exists before applying again.", plan.Name.ValueString(), err.Error()))
		default:
			resp.Diagnostics.AddError("Failed to create OIDC trust", err.Error())
		}
		return
	}

	state := plan
	if err := applyOIDCTrust(rec, &state); err != nil {
		resp.Diagnostics.AddError("Failed to read the created OIDC trust", err.Error())
		return
	}
	// What the configuration says stays, however the platform spells it.
	state.Issuer, state.Policy = plan.Issuer, plan.Policy

	// A trust is created active. Disabling it is a second request; the trust exists by then,
	// so a failure keeps it in the state (tainted) rather than leaving it unmanaged.
	if isSet(plan.Status) && plan.Status.ValueString() != rec.Status {
		patched, err := patchOIDCTrust(r.osaasContext, rec.ID, map[string]interface{}{"status": plan.Status.ValueString()})
		if err != nil {
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			resp.Diagnostics.AddError("The OIDC trust was created but could not be set "+plan.Status.ValueString(),
				fmt.Sprintf("%s. The trust %s exists and is %s; it is marked tainted, so the next apply replaces it.", err.Error(), rec.ID, rec.Status))
			return
		}
		if err := applyOIDCTrust(patched, &state); err != nil {
			resp.Diagnostics.AddError("Failed to read the OIDC trust", err.Error())
			return
		}
		state.Issuer, state.Policy = plan.Issuer, plan.Policy
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OIDCTrustResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OIDCTrustResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Gone is confirmed over several attempts, so one transient "trust_not_found" does not
	// drop the trust from state and plan a second one. Only the exact reason counts as gone.
	rec, exists, err := readConfirmed(func() (*oidcTrustRecord, bool, error) {
		rec, err := getOIDCTrust(r.osaasContext, state.ID.ValueString())
		if isTrustNotFound(err) {
			return nil, false, nil
		}
		return rec, err == nil && rec != nil, err
	})
	if err != nil || !exists {
		switch {
		case err == nil:
			resp.State.RemoveResource(ctx)
		default:
			resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		}
		return
	}
	if err := applyOIDCTrust(rec, &state); err != nil {
		resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OIDCTrustResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state OIDCTrustResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	next := state
	// What the configuration says about the policy is kept whatever happens below.
	next.Policy = plan.Policy

	fail := func(summary string, err error) {
		// Keep what was already applied, so that the state does not claim otherwise.
		resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
		resp.Diagnostics.AddError(summary, err.Error())
	}

	if !sameJSON([]byte(plan.Policy.ValueString()), []byte(state.Policy.ValueString())) {
		rec, err := replaceOIDCTrustPolicy(r.osaasContext, id, json.RawMessage(plan.Policy.ValueString()), state.PolicyVersion.ValueInt64())
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.StatusCode == http.StatusConflict {
				resp.Diagnostics.AddError("The policy changed outside Terraform",
					fmt.Sprintf("The policy of OIDC trust %s changed outside Terraform since version %d. Nothing was changed. "+
						"Run terraform plan again to see the difference.", id, state.PolicyVersion.ValueInt64()))
				return
			}
			resp.Diagnostics.AddError("Failed to replace the policy of the OIDC trust", err.Error())
			return
		}
		if err := applyOIDCTrust(rec, &next); err != nil {
			resp.Diagnostics.AddError("Failed to read the OIDC trust", err.Error())
			return
		}
		next.Policy = plan.Policy
	}

	fields := map[string]interface{}{}
	if !plan.Name.Equal(state.Name) {
		fields["name"] = plan.Name.ValueString()
	}
	if !plan.Description.Equal(state.Description) {
		fields["description"] = plan.Description.ValueString()
	}
	if !plan.Status.Equal(state.Status) {
		fields["status"] = plan.Status.ValueString()
	}
	if len(fields) > 0 {
		rec, err := patchOIDCTrust(r.osaasContext, id, fields)
		if err != nil {
			fail("Failed to update the OIDC trust", err)
			return
		}
		if err := applyOIDCTrust(rec, &next); err != nil {
			fail("Failed to read the OIDC trust", err)
			return
		}
		next.Policy = plan.Policy
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *OIDCTrustResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OIDCTrustResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := deleteOIDCTrust(r.osaasContext, state.ID.ValueString()); err != nil && !isTrustNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete OIDC trust", err.Error())
	}
}

// ImportState reads the trust with the given id into the state.
func (r *OIDCTrustResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	rec, err := getOIDCTrust(r.osaasContext, req.ID)
	if err != nil {
		if isTrustNotFound(err) {
			resp.Diagnostics.AddError("OIDC trust not found",
				fmt.Sprintf("The workspace has no OIDC trust with id %q. List them with `osc trust list`.", req.ID))
			return
		}
		resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		return
	}
	model := OIDCTrustResourceModel{
		Issuer:      types.StringNull(),
		Policy:      types.StringNull(),
		ClaimChecks: types.MapNull(types.StringType),
	}
	if err := applyOIDCTrust(rec, &model); err != nil {
		resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

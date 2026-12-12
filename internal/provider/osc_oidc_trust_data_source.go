package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	osaasclient "github.com/EyevinnOSC/client-go"
)

var (
	_ datasource.DataSource                   = &OIDCTrustDataSource{}
	_ datasource.DataSourceWithConfigure      = &OIDCTrustDataSource{}
	_ datasource.DataSourceWithValidateConfig = &OIDCTrustDataSource{}
)

func init() {
	RegisteredDataSources = append(RegisteredDataSources, NewOIDCTrustDataSource)
}

func NewOIDCTrustDataSource() datasource.DataSource {
	return &OIDCTrustDataSource{}
}

// OIDCTrustDataSource reads an OIDC trust of the workspace by id or by name.
type OIDCTrustDataSource struct {
	osaasContext *osaasclient.Context
}

type OIDCTrustDataSourceModel struct {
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

func (d *OIDCTrustDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oidc_trust"
}

func (d *OIDCTrustDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an OIDC trust of the workspace, by `id` or by `name`. Set exactly one of them. " +
			"The data source fails when the workspace has no such trust.",
		Attributes: map[string]schema.Attribute{
			"id":              schema.StringAttribute{Optional: true, Computed: true, Description: "The trust id. Set it or `name`."},
			"name":            schema.StringAttribute{Optional: true, Computed: true, Description: "The trust name, unique in the workspace. Set it or `id`."},
			"description":     schema.StringAttribute{Computed: true, Description: "What the trust is for."},
			"issuer":          schema.StringAttribute{Computed: true, Description: "The OIDC issuer URL, as the platform stores it."},
			"audience":        schema.StringAttribute{Computed: true, Description: "The audience the identity token must carry."},
			"subject":         schema.StringAttribute{Computed: true, Description: "The subject, or subject pattern with one `*`, the identity token must carry."},
			"claim_checks":    schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Equality checks on other claims. Null when there are none."},
			"policy":          schema.StringAttribute{Computed: true, Description: "The policy of the minted tokens, as normalised JSON."},
			"max_ttl_seconds": schema.Int64Attribute{Computed: true, Description: "The longest lifetime in seconds of a minted token."},
			"status":          schema.StringAttribute{Computed: true, Description: "`active` or `disabled`."},
			"policy_version":  schema.Int64Attribute{Computed: true, Description: "Version of the stored policy."},
			"created_by":      schema.StringAttribute{Computed: true, Description: "The user who created the trust."},
		},
	}
}

// ValidateConfig requires exactly one of id and name. A value that is not known yet is
// checked when it is.
func (d *OIDCTrustDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var config OIDCTrustDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.ID.IsUnknown() || config.Name.IsUnknown() {
		return
	}
	if config.ID.IsNull() == config.Name.IsNull() {
		resp.Diagnostics.AddError("Set exactly one of id and name",
			"Set either `id` or `name` to say which OIDC trust to read, not both and not neither.")
	}
}

func (d *OIDCTrustDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	osaasContext, ok := req.ProviderData.(*osaasclient.Context)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *osaasclient.Context, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}
	d.osaasContext = osaasContext
}

func (d *OIDCTrustDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config OIDCTrustDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var rec *oidcTrustRecord
	var err error
	if !config.ID.IsNull() {
		rec, err = getOIDCTrust(d.osaasContext, config.ID.ValueString())
		if isTrustNotFound(err) {
			resp.Diagnostics.AddError("OIDC trust not found",
				fmt.Sprintf("The workspace has no OIDC trust with id %q.", config.ID.ValueString()))
			return
		}
	} else {
		rec, err = findOIDCTrustByName(d.osaasContext, config.Name.ValueString())
		if err == nil && rec == nil {
			resp.Diagnostics.AddError("OIDC trust not found",
				fmt.Sprintf("The workspace has no OIDC trust named %q.", config.Name.ValueString()))
			return
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		return
	}
	model := OIDCTrustResourceModel{Issuer: types.StringNull(), Policy: types.StringNull(), ClaimChecks: types.MapNull(types.StringType)}
	if err := applyOIDCTrust(rec, &model); err != nil {
		resp.Diagnostics.AddError("Failed to read OIDC trust", err.Error())
		return
	}
	out := OIDCTrustDataSourceModel(model)
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	osaasclient "github.com/EyevinnOSC/client-go"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource              = &SecretResource{}
	_ resource.ResourceWithConfigure = &SecretResource{}
)

func init() {
	RegisteredResources = append(RegisteredResources, NewSecretResource)
}

// NewSecretResource is a helper function to simplify the provider implementation.
func NewSecretResource() resource.Resource {
	return &SecretResource{}
}

func (r *SecretResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	osaasContext, ok := req.ProviderData.(*osaasclient.Context)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *OscClient, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	r.osaasContext = osaasContext
}

// SecretResource is the resource implementation.
type SecretResource struct {
	osaasContext *osaasclient.Context
}

type SecretResourceModel struct {
	ServiceIds  []types.String `tfsdk:"service_ids"`
	SecretName  types.String   `tfsdk:"secret_name"`
	SecretValue types.String   `tfsdk:"secret_value"`
	Ref         types.String   `tfsdk:"ref"`
}

// Metadata returns the resource type name.
func (r *SecretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

// Schema defines the schema for the resource.
func (r *SecretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Create Secrets in one or several Services. A change of secret_value or service_ids is made in place; " +
			"running instances read the new value when they start.",
		Attributes: map[string]schema.Attribute{
			"service_ids": schema.ListAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Ids of the services the secret is created in. A service removed from the list has the secret deleted from it.",
			},
			"secret_name": schema.StringAttribute{
				Required:      true,
				Description:   "Secret name. Changing this replaces the secret.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"secret_value": schema.StringAttribute{
				Required:    true,
				Sensitive:   true,
				Description: "Secret value. A change is written to the services in place. A change made outside Terraform is not detected, since OSC does not return secret values.",
			},
			"ref": schema.StringAttribute{
				Description:   "Reference to the secret, `{{secrets.<name>}}`, to use as a parameter value in an osc_instance of one of the services.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// secretKey is one secret in one service, as written by one configured provider.
type secretKey struct {
	ctx             *osaasclient.Context
	serviceID, name string
}

type secretEntry struct {
	sync.Mutex
	written bool
}

// writtenSecrets records the secrets this provider process has written. Terraform runs a
// plan or an apply in a process of its own, so the record covers one run.
//
// A replacement under create_before_destroy (-replace, taint, replace_triggered_by) writes
// the new secret under the old name and then deletes the old resource, which would delete
// the secret just written. The same goes for a resource moved to a new address without a
// moved block. A delete therefore leaves alone what this run has written.
var writtenSecrets sync.Map

func lockSecret(ctx *osaasclient.Context, serviceID, name string) *secretEntry {
	v, _ := writtenSecrets.LoadOrStore(secretKey{ctx, serviceID, name}, &secretEntry{})
	e := v.(*secretEntry)
	e.Lock()
	return e
}

// writeSecret creates the secret in the service, or replaces its value. It stays on POST:
// the batch PUT needs a permission that a narrow access token may not have.
func writeSecret(ctx *osaasclient.Context, serviceID, name, value string) error {
	e := lockSecret(ctx, serviceID, name)
	defer e.Unlock()
	err := deployDo(ctx, http.MethodPost, deployURL(ctx, "/mysecrets/%s", serviceID),
		map[string]string{"secretName": name, "secretData": value}, nil)
	if err == nil {
		e.written = true
	}
	return err
}

// removeSecret deletes the secret from the service, and reports any answer but success as
// an error: OSC answers success for a secret that is already gone, so a 404 is not that.
// It reports true, and deletes nothing, if this run has written the secret.
func removeSecret(ctx *osaasclient.Context, serviceID, name string, diags *diag.Diagnostics) bool {
	e := lockSecret(ctx, serviceID, name)
	defer e.Unlock()
	if e.written {
		diags.AddWarning("Secret kept",
			fmt.Sprintf("Secret %q in service %q was not deleted, because this run also wrote it: "+
				"a replacement or another osc_secret of the same name holds it now.", name, serviceID))
		return true
	}
	if err := deployDo(ctx, http.MethodDelete, deployURL(ctx, "/mysecrets/%s/%s", serviceID, name), nil, nil); err != nil {
		diags.AddError("Error deleting secret",
			fmt.Sprintf("Could not delete secret %q from service %q, it is still stored there: %s", name, serviceID, err))
		return false
	}
	return true
}

func addWriteError(diags *diag.Diagnostics, serviceID, name string, err error) {
	diags.AddError("Error storing secret",
		fmt.Sprintf("Could not store secret %q in service %q: %s", name, serviceID, err))
}

// Create creates the resource and sets the initial Terraform state.
func (r *SecretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan SecretResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.SecretName.ValueString()
	plan.Ref = types.StringValue(secretRef(name))

	var written []types.String
	for _, serviceID := range plan.ServiceIds {
		if err := writeSecret(r.osaasContext, serviceID.ValueString(), name, plan.SecretValue.ValueString()); err != nil {
			addWriteError(&resp.Diagnostics, serviceID.ValueString(), name, err)
			// Keep track of the services that did get it, so that it can be removed.
			if len(written) > 0 {
				plan.ServiceIds = written
				resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			}
			return
		}
		written = append(written, serviceID)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read checks that each service still has a secret of this name. OSC lists names only,
// so a changed value cannot be detected.
func (r *SecretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state SecretResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := state.SecretName.ValueString()
	present := []types.String{}
	for _, serviceID := range state.ServiceIds {
		var refused error
		names, _, err := readConfirmed(func() ([]string, bool, error) {
			names, err := listSecretNames(r.osaasContext, serviceID.ValueString())
			// A refusal does not change on asking again, so it ends the attempts.
			if isForbidden(err) {
				refused = err
				return nil, true, nil
			}
			return names, err == nil, err
		})
		switch {
		case refused != nil:
			// A token may be allowed to write secrets without being allowed to list them.
			resp.Diagnostics.AddWarning("Secret not checked",
				fmt.Sprintf("Could not list the secrets of service %q, so it is not known whether %q is still there: %s",
					serviceID.ValueString(), name, refused))
			present = append(present, serviceID)
		case err != nil:
			resp.Diagnostics.AddError("Error reading secret",
				fmt.Sprintf("Could not list the secrets of service %q: %s", serviceID.ValueString(), err))
			return
		case slices.Contains(names, name):
			present = append(present, serviceID)
		}
	}

	if len(present) == 0 && len(state.ServiceIds) > 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ServiceIds = present
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// listSecretNames returns the names of the service's secrets.
func listSecretNames(ctx *osaasclient.Context, serviceID string) ([]string, error) {
	var secrets []struct {
		SecretName string `json:"secretName"`
	}
	if err := deployDo(ctx, http.MethodGet, deployURL(ctx, "/mysecrets/%s", serviceID), nil, &secrets); err != nil {
		return nil, err
	}
	names := make([]string, len(secrets))
	for i, s := range secrets {
		names[i] = s.SecretName
	}
	return names, nil
}

func isForbidden(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusForbidden
}

// Update writes the secret to the planned services and then deletes it from the services
// that are no longer listed.
func (r *SecretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state SecretResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only reached with lifecycle ignore_changes on the value after a failed write left the
	// state without one. There is then no value to write.
	if plan.SecretValue.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("secret_value"), "Secret value unknown after a failed update",
			"An earlier apply could not store the secret everywhere, so the state holds no value. "+
				"Remove secret_value from ignore_changes and apply once with the value to store.")
		return
	}

	name := plan.SecretName.ValueString()
	planned := plan.ServiceIds

	var written []types.String
	for _, serviceID := range planned {
		if err := writeSecret(r.osaasContext, serviceID.ValueString(), name, plan.SecretValue.ValueString()); err != nil {
			addWriteError(&resp.Diagnostics, serviceID.ValueString(), name, err)
			// With a new value, which one each service holds is not known now. Without one
			// in the state, the next apply writes it again whatever the configuration says.
			if !plan.SecretValue.Equal(state.SecretValue) {
				state.SecretValue = types.StringNull()
			}
			state.ServiceIds = append(state.ServiceIds, missingFrom(written, state.ServiceIds)...)
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
		written = append(written, serviceID)
	}

	// A service whose delete fails stays in the state, so that the next apply tries again.
	for _, serviceID := range missingFrom(state.ServiceIds, planned) {
		if !removeSecret(r.osaasContext, serviceID.ValueString(), name, &resp.Diagnostics) {
			plan.ServiceIds = append(plan.ServiceIds, serviceID)
		}
	}

	plan.Ref = types.StringValue(secretRef(name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// missingFrom returns the ids in a that are not in b.
func missingFrom(a, b []types.String) []types.String {
	var out []types.String
	for _, id := range a {
		if !slices.Contains(b, id) {
			out = append(out, id)
		}
	}
	return out
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *SecretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state SecretResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Every service is tried, so that as few as possible keep the secret.
	var failed []types.String
	for _, serviceID := range state.ServiceIds {
		if !removeSecret(r.osaasContext, serviceID.ValueString(), state.SecretName.ValueString(), &resp.Diagnostics) {
			failed = append(failed, serviceID)
		}
	}
	// Keep only the services that may still have the secret: a later delete of this object,
	// as one left over from create_before_destroy, must not reach the others again.
	if len(failed) > 0 {
		state.ServiceIds = failed
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

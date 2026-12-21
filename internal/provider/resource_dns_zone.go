package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	dynz "github.com/pfisterer/dynamic-zones/client-go"
)

var (
	_ resource.Resource                = (*dnsZoneResource)(nil)
	_ resource.ResourceWithConfigure   = (*dnsZoneResource)(nil)
	_ resource.ResourceWithImportState = (*dnsZoneResource)(nil)
)

// NewDNSZoneResource creates the resource dhbwcloud_dns_zone: a DNS zone created with POST /v1/zones/{zone} (synchronous, the answer carries the TSIG key) and deleted with DELETE.
func NewDNSZoneResource() resource.Resource { return &dnsZoneResource{} }

type dnsZoneResource struct{ clients *Clients }

type dnsZoneModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	TSIGKeyName   types.String `tfsdk:"tsig_key_name"`
	TSIGAlgorithm types.String `tfsdk:"tsig_algorithm"`
	TSIGKey       types.String `tfsdk:"tsig_key"`
	UpdateServer  types.String `tfsdk:"update_server"`
	UpdateAddress types.String `tfsdk:"update_server_address"`
	UpdatePort    types.Int64  `tfsdk:"update_port"`
}

func (r *dnsZoneResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_zone"
}

// zoneNameValidator accepts the canonical zone spelling of the API: lower case, no trailing dot. The server stores zones that way, so any other spelling would come back different from the configuration.
type zoneNameValidator struct{}

func (zoneNameValidator) Description(context.Context) string {
	return "Kleingeschriebener Zonenname ohne Punkt am Ende"
}
func (v zoneNameValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (zoneNameValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	if s == "" || s != strings.ToLower(strings.TrimSpace(s)) || strings.HasSuffix(s, ".") {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid zone name", fmt.Sprintf("The zone name must be lowercase and must not end with a dot, e.g. lab.example.org; got %q. The API stores zones in this form.", s))
	}
}

func (r *dnsZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A DNS zone in the DHBW Cloud. Which names may be created and how many zones a person can have is determined by the DNS API; its message is shown unchanged. The zone's TSIG key is stored in the state (sensitive) and used by dhbwcloud_dns_record. terraform destroy deletes the zone with all records for all owners.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Name of the zone.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{zoneNameValidator{}}, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description: "Name of the zone, lowercase and without a trailing dot (this is how the API stores it). A change replaces the zone."},
			"tsig_key_name":         schema.StringAttribute{Computed: true, Description: "Name of the TSIG key used to write records of the zone.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"tsig_algorithm":        schema.StringAttribute{Computed: true, Description: "Algorithm of the TSIG key, e.g. hmac-sha256.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"tsig_key":              schema.StringAttribute{Computed: true, Sensitive: true, Description: "TSIG key of the zone. With a read-only API token the API does not return it; the state then keeps the known value.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"update_server":         schema.StringAttribute{Computed: true, Description: updateServerDescription, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"update_server_address": schema.StringAttribute{Computed: true, Description: updateAddressDescription, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"update_port":           schema.Int64Attribute{Computed: true, Description: updatePortDescription, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
		},
	}
}

func (r *dnsZoneResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics); ok {
		r.clients = c
	}
}

func (r *dnsZoneResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// The server stores zones lower case without a trailing dot; importing another spelling would plan a replacement of the zone.
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(req.ID)), ".")
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), name)...)
}

// dnsAPI returns the DNS client or reports why there is none.
func dnsAPI(c *Clients, diags *diag.Diagnostics) *dynz.ClientWithResponses {
	if c == nil || c.DNS == nil {
		msg := "The provider is not configured."
		if c != nil && c.DNSErr != nil {
			msg = c.DNSErr.Error()
		}
		diags.AddError("DNS not configured", msg)
		return nil
	}
	return c.DNS
}

// tsigKey is a zone's TSIG key; it never goes into a diagnostic.
type tsigKey struct{ Name, Algorithm, Key string }

func (k tsigKey) complete() bool { return k.Name != "" && k.Algorithm != "" && k.Key != "" }

// keyOf takes the TSIG key out of a zone as the API answers it (wrapped in success on create and in zoneData on GET; the generated client describes both). A read-only token gets an empty key list, a nil zone gives an empty key.
func keyOf(z *dynz.AppZoneDataResponse) tsigKey {
	if z == nil || z.ZoneKeys == nil || len(*z.ZoneKeys) == 0 {
		return tsigKey{}
	}
	k := (*z.ZoneKeys)[0]
	return tsigKey{Name: deref(k.Keyname), Algorithm: deref(k.Algorithm), Key: deref(k.Key)}
}

// zoneOfGet is the zone in the answer of GET /v1/zones/{zone}, nil when there is none.
func zoneOfGet(res *dynz.GetZoneResponse) *dynz.AppZoneDataResponse {
	if res == nil || res.JSON200 == nil {
		return nil
	}
	return res.JSON200.ZoneData
}

func (r *dnsZoneResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dnsZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	res, err := api.CreateZoneWithResponse(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("DNS zone could not be created", err.Error())
		return
	}
	if res.StatusCode() != http.StatusCreated && res.StatusCode() != http.StatusOK {
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	var created *dynz.AppZoneDataResponse
	if res.JSON201 != nil {
		created = res.JSON201.Success
	}
	k := keyOf(created)
	if !k.complete() {
		// The zone exists now but its key is unknown; an error would leave an unmanaged zone, so state it and let the next refresh read the key.
		resp.Diagnostics.AddWarning("TSIG key missing in the response", "The zone was created, but the API response did not contain a TSIG key. It is read on the next refresh.")
	}
	plan.ID = types.StringValue(name)
	u := updateServerValues(ctx, r.clients, &resp.Diagnostics)
	plan.UpdateServer, plan.UpdateAddress, plan.UpdatePort = u.Server, u.Address, u.Port
	if k.complete() {
		plan.TSIGKeyName, plan.TSIGAlgorithm, plan.TSIGKey = types.StringValue(k.Name), types.StringValue(k.Algorithm), types.StringValue(k.Key)
	} else {
		plan.TSIGKeyName, plan.TSIGAlgorithm, plan.TSIGKey = types.StringNull(), types.StringNull(), types.StringNull()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *dnsZoneResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st dnsZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := api.GetZoneWithResponse(ctx, st.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("DNS zone could not be read", err.Error())
		return
	}
	switch {
	case res.StatusCode() == http.StatusNotFound:
		resp.State.RemoveResource(ctx)
		return
	case isNotOwner(res.StatusCode(), res.Body):
		// The server answers 403 when the caller is no longer an owner of the zone; for this state it is gone.
		resp.Diagnostics.AddWarning("DNS zone no longer accessible", fmt.Sprintf("According to the DNS API, the zone %s is no longer yours and is removed from the state. The zone itself remains.", st.Name.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	case res.StatusCode() != http.StatusOK:
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	st.ID = st.Name
	// The nameserver may move; a refresh follows it, and keeps what the state knows when the address cannot be read.
	if u := updateServerValues(ctx, r.clients, &resp.Diagnostics); !u.Server.IsNull() || st.UpdateServer.IsNull() || st.UpdateServer.IsUnknown() {
		st.UpdateServer, st.UpdateAddress, st.UpdatePort = u.Server, u.Address, u.Port
	}
	// A read-only token gets the zone without its key; what the state knows stays.
	if k := keyOf(zoneOfGet(res)); k.complete() {
		st.TSIGKeyName = types.StringValue(k.Name)
		st.TSIGAlgorithm = types.StringValue(k.Algorithm)
		st.TSIGKey = types.StringValue(k.Key)
	} else if st.TSIGKey.IsNull() || st.TSIGKey.IsUnknown() {
		st.TSIGKeyName, st.TSIGAlgorithm, st.TSIGKey = types.StringNull(), types.StringNull(), types.StringNull()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
}

// Update is never called: the only configurable attribute forces replacement.
func (r *dnsZoneResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Zone cannot be changed", "Changing the zone name replaces the zone; this path should never be reached.")
}

func (r *dnsZoneResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st dnsZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := api.DeleteZoneWithResponse(ctx, st.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("DNS zone could not be deleted", err.Error())
		return
	}
	switch res.StatusCode() {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
	default:
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
	}
}

// isNotOwner reports the one 403 of GET /v1/zones/{zone} that means the zone is no longer the caller's. The server answers it with the code not_owner; older servers answer it with the generic code forbidden, shared with 403s for a wrong kind of token (zone-events ingest token, platform identity), so for them only the text "Kein Eigentümer dieser Zone." (or "Not an owner of this zone." with Accept-Language en) counts. Every other 403 must stay an error so a misconfigured token never empties the state.
func isNotOwner(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	var b apiErrorBody
	_ = json.Unmarshal(body, &b)
	if b.Code == "not_owner" {
		return true
	}
	t := strings.ToLower(b.text())
	return strings.Contains(t, "kein eigentümer") || strings.Contains(t, "not an owner")
}

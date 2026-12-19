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
		resp.Diagnostics.AddAttributeError(req.Path, "Ungültiger Zonenname", fmt.Sprintf("Der Zonenname muss kleingeschrieben sein und darf nicht mit einem Punkt enden, z. B. labor.example.org; erhalten %q. Die API speichert Zonen in dieser Schreibweise.", s))
	}
}

func (r *dnsZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Eine DNS-Zone in der DHBW Cloud. Welche Namen angelegt werden dürfen und wie viele Zonen eine Person hat, bestimmt die DNS-API; ihre Meldung wird unverändert angezeigt. Der TSIG-Schlüssel der Zone steht im State (sensitive) und wird von dhbwcloud_dns_record genutzt. terraform destroy löscht die Zone mit allen Einträgen für alle Besitzer.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Name der Zone.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{zoneNameValidator{}}, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description: "Name der Zone, kleingeschrieben und ohne Punkt am Ende (so speichert ihn die API). Eine Änderung ersetzt die Zone."},
			"tsig_key_name":  schema.StringAttribute{Computed: true, Description: "Name des TSIG-Schlüssels, mit dem Einträge der Zone geschrieben werden.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"tsig_algorithm": schema.StringAttribute{Computed: true, Description: "Algorithmus des TSIG-Schlüssels, z. B. hmac-sha256.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"tsig_key":       schema.StringAttribute{Computed: true, Sensitive: true, Description: "TSIG-Schlüssel der Zone. Mit einem nur lesenden API-Token liefert die API ihn nicht; der State behält dann den bekannten Wert.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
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
		msg := "Der Provider ist nicht konfiguriert."
		if c != nil && c.DNSErr != nil {
			msg = c.DNSErr.Error()
		}
		diags.AddError("DNS nicht konfiguriert", msg)
		return nil
	}
	return c.DNS
}

// tsigKey is a zone's TSIG key; it never goes into a diagnostic.
type tsigKey struct{ Name, Algorithm, Key string }

func (k tsigKey) complete() bool { return k.Name != "" && k.Algorithm != "" && k.Key != "" }

// parseZoneBody reads the key of a zone out of the raw answer. The server wraps the zone as {"success": zone} on create and {"zoneData": zone} on GET, which the generated client does not describe (it types both as the bare zone), so the body is parsed here. The bare form is accepted as well. A read-only token gets an empty key list.
func parseZoneBody(body []byte) (tsigKey, bool) {
	var b struct {
		Success  *dynz.AppZoneDataResponse `json:"success"`
		ZoneData *dynz.AppZoneDataResponse `json:"zoneData"`
		dynz.AppZoneDataResponse
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return tsigKey{}, false
	}
	z := &b.AppZoneDataResponse
	if b.Success != nil {
		z = b.Success
	} else if b.ZoneData != nil {
		z = b.ZoneData
	}
	if z.ZoneKeys == nil || len(*z.ZoneKeys) == 0 {
		return tsigKey{}, true
	}
	k := (*z.ZoneKeys)[0]
	return tsigKey{Name: deref(k.Keyname), Algorithm: deref(k.Algorithm), Key: deref(k.Key)}, true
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
		resp.Diagnostics.AddError("DNS-Zone konnte nicht angelegt werden", err.Error())
		return
	}
	if res.StatusCode() != http.StatusCreated && res.StatusCode() != http.StatusOK {
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	k, ok := parseZoneBody(res.Body)
	if !ok || !k.complete() {
		// The zone exists now but its key is unknown; an error would leave an unmanaged zone, so state it and let the next refresh read the key.
		resp.Diagnostics.AddWarning("TSIG-Schlüssel fehlt in der Antwort", "Die Zone wurde angelegt, aber die Antwort der API enthielt keinen TSIG-Schlüssel. Er wird beim nächsten Refresh gelesen.")
	}
	plan.ID = types.StringValue(name)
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
		resp.Diagnostics.AddError("DNS-Zone konnte nicht gelesen werden", err.Error())
		return
	}
	switch {
	case res.StatusCode() == http.StatusNotFound:
		resp.State.RemoveResource(ctx)
		return
	case isNotOwner(res.StatusCode(), res.Body):
		// The server answers 403 when the caller is no longer an owner of the zone; for this state it is gone.
		resp.Diagnostics.AddWarning("DNS-Zone nicht mehr zugänglich", fmt.Sprintf("Die Zone %s gehört dir laut DNS-API nicht mehr und wird aus dem State entfernt. Die Zone selbst bleibt bestehen.", st.Name.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	case res.StatusCode() != http.StatusOK:
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	st.ID = st.Name
	// A read-only token gets the zone without its key; what the state knows stays.
	if k, ok := parseZoneBody(res.Body); ok && k.complete() {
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
	resp.Diagnostics.AddError("Zone kann nicht geändert werden", "Eine Änderung des Zonennamens ersetzt die Zone; dieser Pfad sollte nie erreicht werden.")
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
		resp.Diagnostics.AddError("DNS-Zone konnte nicht gelöscht werden", err.Error())
		return
	}
	switch res.StatusCode() {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
	default:
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
	}
}

// isNotOwner reports the one 403 of GET /v1/zones/{zone} that means the zone is no longer the caller's: the server's text "Kein Eigentümer dieser Zone." (or "Not an owner of this zone." with Accept-Language en). Its code is only the generic "forbidden", shared with 403s for a wrong kind of token (zone-events ingest token, platform identity), which must stay errors so a misconfigured token never empties the state.
func isNotOwner(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	var b apiErrorBody
	_ = json.Unmarshal(body, &b)
	t := strings.ToLower(b.text())
	return strings.Contains(t, "kein eigentümer") || strings.Contains(t, "not an owner")
}

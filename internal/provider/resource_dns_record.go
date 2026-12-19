package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	dynz "github.com/pfisterer/dynamic-zones/client-go"
)

var (
	_ resource.Resource                = (*dnsRecordResource)(nil)
	_ resource.ResourceWithConfigure   = (*dnsRecordResource)(nil)
	_ resource.ResourceWithImportState = (*dnsRecordResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*dnsRecordResource)(nil)
)

// NewDNSRecordResource creates the resource dhbwcloud_dns_record: one A or AAAA record written through /v1/dns/records/create and /delete with the TSIG key of its zone, which is read from the zone before every call and never stored.
func NewDNSRecordResource() resource.Resource { return &dnsRecordResource{} }

type dnsRecordResource struct{ clients *Clients }

type dnsRecordModel struct {
	ID    types.String `tfsdk:"id"`
	Zone  types.String `tfsdk:"zone"`
	Name  types.String `tfsdk:"name"`
	Type  types.String `tfsdk:"type"`
	Value types.String `tfsdk:"value"`
	TTL   types.Int64  `tfsdk:"ttl"`
}

func (r *dnsRecordResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_record"
}

// recordTypeValidator allows the two types the API writes; it refuses everything else at plan time instead of with a 400 during apply.
type recordTypeValidator struct{}

func (recordTypeValidator) Description(context.Context) string { return "A oder AAAA" }
func (v recordTypeValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (recordTypeValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if t := req.ConfigValue.ValueString(); t != "A" && t != "AAAA" {
		resp.Diagnostics.AddAttributeError(req.Path, "Nicht unterstützter Typ", fmt.Sprintf("Die DNS-API schreibt nur A- und AAAA-Einträge (in Großbuchstaben); erhalten %q.", t))
	}
}

func (r *dnsRecordResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Ein A- oder AAAA-Eintrag in einer DNS-Zone. Die API schreibt einen Eintrag als Ersetzen aller Werte desselben Namens und Typs und löscht ebenso den ganzen Satz; deshalb lehnt die Ressource einen zweiten Wert für einen Namen und Typ ab, der schon einen anderen hat, statt ihn zu überschreiben. Den TSIG-Schlüssel liest die Ressource vor jedem Aufruf aus der Zone und speichert ihn nicht. Mit einem nur lesenden API-Token ist weder Anlegen noch Lesen möglich (die API gibt dann den Schlüssel nicht heraus).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "<zone>/<name>/<type>/<value> in der Schreibweise der Konfiguration; so wird auch importiert (der Wert darf Schrägstriche enthalten).", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"zone": schema.StringAttribute{Required: true, Validators: []validator.String{zoneNameValidator{}}, PlanModifiers: replace,
				Description: "Name der Zone, kleingeschrieben und ohne Punkt am Ende, z. B. labor.example.org. Eine Änderung ersetzt den Eintrag."},
			"name": schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{nameRequiresReplace()},
				Description: "Name des Eintrags relativ zur Zone (www), als vollständiger Name mit Punkt am Ende (www.labor.example.org.) oder @ beziehungsweise leer für die Zone selbst. Beim Vergleich mit der API werden Groß-/Kleinschreibung ignoriert und der Name zum vollständigen Namen mit Punkt am Ende ergänzt; im State bleibt deine Schreibweise. Eine Änderung, die einen anderen Namen ergibt, ersetzt den Eintrag; eine andere Schreibweise desselben Namens (www, WWW, www.labor.example.org.) übernimmt nur die neue Schreibweise in den State, ohne die API aufzurufen."},
			"type": schema.StringAttribute{Required: true, Validators: []validator.String{recordTypeValidator{}}, PlanModifiers: replace,
				Description: "A oder AAAA (Großbuchstaben); mehr schreibt die API nicht. Eine Änderung ersetzt den Eintrag."},
			"value": schema.StringAttribute{Required: true, PlanModifiers: replace,
				Description: "IPv4-Adresse (A) oder IPv6-Adresse (AAAA). Beim Vergleich mit der API zählt die Adresse, nicht die Schreibweise (2001:db8::1 und 2001:0db8:0:0:0:0:0:1 sind gleich); im State bleibt deine Schreibweise. Eine Änderung ersetzt den Eintrag."},
			"ttl": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(300), Validators: []validator.Int64{int64validator.Between(1, 2147483647)},
				Description: "Gültigkeit in Sekunden (1 bis 2147483647), Standard 300. Eine Änderung wird an Ort und Stelle geschrieben, der Eintrag bleibt bestehen; wird sie außerhalb geändert, zeigt der nächste Refresh den Wert der API."},
		},
	}
}

// nameRequiresReplace replaces the record only when the new name is another name, not when it spells the same one differently (www, WWW, www.<zone>.): the API sees one record either way, and a replacement would delete the set the new instance has just adopted. An unknown zone or name replaces, as a zone change does anyway.
func nameRequiresReplace() planmodifier.String {
	return stringplanmodifier.RequiresReplaceIf(func(ctx context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
		var planZone, stateZone types.String
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("zone"), &planZone)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("zone"), &stateZone)...)
		if resp.Diagnostics.HasError() || !known(planZone) || !known(stateZone) || !known(req.PlanValue) || !known(req.StateValue) {
			resp.RequiresReplace = true
			return
		}
		resp.RequiresReplace = normalizeName(req.PlanValue.ValueString(), planZone.ValueString()) != normalizeName(req.StateValue.ValueString(), stateZone.ValueString())
	}, "Ersetzt den Eintrag, wenn der Name einen anderen vollständigen Namen ergibt.", "Ersetzt den Eintrag, wenn der Name einen anderen vollständigen Namen ergibt.")
}

// ModifyPlan checks that the value is an address of the family the type names, which can only be done with both attributes in view. When only the spelling of the name changes (no replacement, see nameRequiresReplace), the id, which carries the configured spelling, becomes unknown so Update can set it.
func (r *dnsRecordResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var m dnsRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !req.State.Raw.IsNull() {
		var st dnsRecordModel
		resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
		if !resp.Diagnostics.HasError() && !m.Name.Equal(st.Name) {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), types.StringUnknown())...)
		}
	}
	if m.Type.IsUnknown() || m.Value.IsUnknown() || m.Type.IsNull() || m.Value.IsNull() {
		return
	}
	if _, ok := normalizeValue(m.Type.ValueString(), m.Value.ValueString()); !ok {
		want := "IPv4-Adresse"
		if m.Type.ValueString() == "AAAA" {
			want = "IPv6-Adresse"
		}
		resp.Diagnostics.AddAttributeError(pathOf("value"), "Ungültiger Wert", fmt.Sprintf("Für einen %s-Eintrag wird eine %s erwartet; erhalten %q.", m.Type.ValueString(), want, m.Value.ValueString()))
	}
}

func (r *dnsRecordResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics); ok {
		r.clients = c
	}
}

// normalizeName returns the name the way the API lists it: absolute, with a trailing dot, lower case. It mirrors the server, which turns an empty name or @ into the zone itself, keeps a name with a trailing dot and appends the zone to every other.
func normalizeName(name, zone string) string {
	zoneFQDN := strings.ToLower(zone) + "."
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case n == "" || n == "@":
		return zoneFQDN
	case strings.HasSuffix(n, "."):
		return n
	default:
		return n + "." + zoneFQDN
	}
}

// normalizeValue returns the address in the one spelling the API reports (an AXFR renders IPs canonically) and whether it is an address of the family the type names.
func normalizeValue(typ, value string) (string, bool) {
	a, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		return "", false
	}
	switch typ {
	case "A":
		if !a.Is4() {
			return "", false
		}
	case "AAAA":
		if !a.Is6() || a.Is4In6() {
			return "", false
		}
	}
	return a.String(), true
}

func recordID(zone, name, typ, value string) string {
	return zone + "/" + name + "/" + typ + "/" + value
}

func (r *dnsRecordResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// The value may contain a slash, so only the first three separators split.
	parts := strings.SplitN(req.ID, "/", 4)
	if len(parts) != 4 || parts[0] == "" || parts[2] == "" || parts[3] == "" {
		resp.Diagnostics.AddError("Ungültige Import-ID", fmt.Sprintf("Erwartet wird <zone>/<name>/<type>/<value>, z. B. labor.example.org/www/A/192.0.2.10; erhalten %q.", req.ID))
		return
	}
	// Spelling the schema validators would refuse (zone case, type case, value) is normalised or refused here, so an imported record does not plan a replacement.
	zone := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(parts[0])), ".")
	typ := strings.ToUpper(parts[2])
	if typ != "A" && typ != "AAAA" {
		resp.Diagnostics.AddError("Ungültige Import-ID", fmt.Sprintf("Der Typ muss A oder AAAA sein; erhalten %q.", parts[2]))
		return
	}
	if _, ok := normalizeValue(typ, parts[3]); !ok {
		resp.Diagnostics.AddError("Ungültige Import-ID", fmt.Sprintf("Der Wert %q ist keine passende Adresse für Typ %s.", parts[3], typ))
		return
	}
	for k, v := range map[string]string{"zone": zone, "name": parts[1], "type": typ, "value": parts[3], "id": recordID(zone, parts[1], typ, parts[3])} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, pathOf(k), v)...)
	}
}

// zoneKey reads the TSIG key of a zone from GET /v1/zones/{zone}. gone reports a zone that does not exist. A zone without a key in the answer means the token may not see it (read-only) and is reported with the read-only message; the key itself never appears in an error.
func (r *dnsRecordResource) zoneKey(ctx context.Context, api *dynz.ClientWithResponses, zone string) (k tsigKey, gone bool, err *errDiag) {
	res, e := api.GetZoneWithResponse(ctx, zone)
	if e != nil {
		return k, false, &errDiag{summary: "DNS-Zone konnte nicht gelesen werden", detail: e.Error()}
	}
	switch {
	case res.StatusCode() == http.StatusNotFound:
		return k, true, nil
	case isNotOwner(res.StatusCode(), res.Body):
		// Not an owner (any more): for the record the zone is as good as gone, but say so.
		return k, true, &errDiag{summary: "DNS-Zone nicht mehr zugänglich", detail: "Die Zone " + zone + " gehört dir laut DNS-API nicht mehr."}
	case res.StatusCode() != http.StatusOK:
		d := APIError("DNS", res.StatusCode(), res.Body)
		return k, false, &errDiag{summary: d.Summary(), detail: d.Detail()}
	}
	k = keyOf(zoneOfGet(res))
	if !k.complete() {
		d := APIError("DNS", http.StatusForbidden, []byte(`{"code":"read_only"}`))
		return k, false, &errDiag{summary: d.Summary(), detail: "Die API gibt den TSIG-Schlüssel der Zone " + zone + " nicht heraus, weil das Token nur lesen darf; ohne ihn lassen sich Einträge weder lesen noch schreiben. Erzeuge im Portal ein Token mit Schreibrecht."}
	}
	return k, false, nil
}

type errDiag struct{ summary, detail string }

// listRecords reads the records of a zone over the zone transfer, authenticated with the zone's TSIG key in the three headers the endpoint requires.
func (r *dnsRecordResource) listRecords(ctx context.Context, api *dynz.ClientWithResponses, zone string, k tsigKey) ([]dynz.AppDNSRecord, *errDiag) {
	res, err := api.ListDnsRecordsWithResponse(ctx, &dynz.ListDnsRecordsParams{Zone: zone, XDNSKeyName: k.Name, XDNSKeyAlgorithm: k.Algorithm, XDNSKey: k.Key})
	if err != nil {
		return nil, &errDiag{summary: "DNS-Einträge konnten nicht gelesen werden", detail: err.Error()}
	}
	if res.StatusCode() != http.StatusOK {
		d := APIError("DNS", res.StatusCode(), res.Body)
		return nil, &errDiag{summary: d.Summary(), detail: d.Detail()}
	}
	if res.JSON200 == nil || res.JSON200.Records == nil {
		return nil, nil
	}
	return *res.JSON200.Records, nil
}

// sameSet returns the records of name and type (normalised) among recs.
func sameSet(recs []dynz.AppDNSRecord, fqdn, typ string) []dynz.AppDNSRecord {
	var out []dynz.AppDNSRecord
	for _, rec := range recs {
		if strings.ToLower(deref(rec.Name)) == fqdn && strings.EqualFold(deref(rec.Type), typ) {
			out = append(out, rec)
		}
	}
	return out
}

func recordValueOf(rec dynz.AppDNSRecord, typ string) string {
	v := deref(rec.Value)
	if n, ok := normalizeValue(typ, v); ok {
		return n
	}
	return v
}

func (r *dnsRecordResource) body(m dnsRecordModel, k tsigKey) dynz.AppDNSRecordRequest {
	ttl := int(m.TTL.ValueInt64())
	return dynz.AppDNSRecordRequest{
		Zone: ptr(m.Zone.ValueString()), Name: ptr(m.Name.ValueString()), Type: ptr(m.Type.ValueString()), Value: ptr(m.Value.ValueString()), Ttl: &ttl,
		KeyName: &k.Name, KeyAlgorithm: &k.Algorithm, Key: &k.Key,
	}
}

func (r *dnsRecordResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dnsRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	zone := plan.Zone.ValueString()
	k, gone, e := r.zoneKey(ctx, api, zone)
	if e != nil && !gone {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	if gone {
		resp.Diagnostics.AddError("Zone nicht gefunden", fmt.Sprintf("Die Zone %s gibt es nicht oder sie gehört dir nicht. Lege sie mit dhbwcloud_dns_zone an.", zone))
		return
	}
	typ := plan.Type.ValueString()
	want, _ := normalizeValue(typ, plan.Value.ValueString())
	recs, e := r.listRecords(ctx, api, zone, k)
	if e != nil {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	for _, rec := range sameSet(recs, normalizeName(plan.Name.ValueString(), zone), typ) {
		if recordValueOf(rec, typ) != want {
			resp.Diagnostics.AddError("Name und Typ haben schon einen anderen Wert", fmt.Sprintf("In %s gibt es für %s (%s) bereits den Wert %s. Die DNS-API ersetzt beim Schreiben alle Werte desselben Namens und Typs, der vorhandene ginge also verloren. Entferne ihn zuerst oder importiere ihn mit terraform import.", zone, plan.Name.ValueString(), typ, deref(rec.Value)))
			return
		}
	}
	body := r.body(plan, k)
	res, err := api.CreateDnsRecordWithResponse(ctx, body)
	if err != nil {
		resp.Diagnostics.AddError("DNS-Eintrag konnte nicht angelegt werden", err.Error())
		return
	}
	if res.StatusCode() != http.StatusCreated && res.StatusCode() != http.StatusOK {
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	plan.ID = types.StringValue(recordID(zone, plan.Name.ValueString(), typ, plan.Value.ValueString()))
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *dnsRecordResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st dnsRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	zone := st.Zone.ValueString()
	k, gone, e := r.zoneKey(ctx, api, zone)
	if gone {
		if e != nil {
			resp.Diagnostics.AddWarning(e.summary, e.detail+" Der Eintrag wird aus dem State entfernt.")
		}
		resp.State.RemoveResource(ctx)
		return
	}
	if e != nil {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	recs, e := r.listRecords(ctx, api, zone, k)
	if e != nil {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	typ := st.Type.ValueString()
	want, _ := normalizeValue(typ, st.Value.ValueString())
	for _, rec := range sameSet(recs, normalizeName(st.Name.ValueString(), zone), typ) {
		if recordValueOf(rec, typ) == want {
			if rec.Ttl != nil {
				st.TTL = types.Int64Value(int64(*rec.Ttl))
			}
			st.ID = types.StringValue(recordID(zone, st.Name.ValueString(), typ, st.Value.ValueString()))
			resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

// Update changes the ttl in place: the API writes a record as an upsert of its set, so writing the same value with the new ttl changes it in place and never deletes anything. A name that only changes its spelling (the other attribute that does not force replacement) needs no call at all; only the state takes the new spelling.
func (r *dnsRecordResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state dnsRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	zone := plan.Zone.ValueString()
	plan.ID = types.StringValue(recordID(zone, plan.Name.ValueString(), plan.Type.ValueString(), plan.Value.ValueString()))
	if plan.TTL.Equal(state.TTL) {
		resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
		return
	}
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	k, gone, e := r.zoneKey(ctx, api, zone)
	if gone {
		resp.Diagnostics.AddError("Zone nicht gefunden", fmt.Sprintf("Die Zone %s gibt es nicht oder sie gehört dir nicht.", zone))
		return
	}
	if e != nil {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	res, err := api.CreateDnsRecordWithResponse(ctx, r.body(plan, k))
	if err != nil {
		resp.Diagnostics.AddError("DNS-Eintrag konnte nicht geändert werden", err.Error())
		return
	}
	if res.StatusCode() != http.StatusCreated && res.StatusCode() != http.StatusOK {
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *dnsRecordResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st dnsRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	api := dnsAPI(r.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	zone := st.Zone.ValueString()
	k, gone, e := r.zoneKey(ctx, api, zone)
	if gone {
		if e != nil {
			resp.Diagnostics.AddWarning(e.summary, e.detail+" Der Eintrag wird aus dem State entfernt, ohne ihn zu löschen.")
		}
		return
	}
	if e != nil {
		resp.Diagnostics.AddError(e.summary, e.detail)
		return
	}
	typ := st.Type.ValueString()
	want, _ := normalizeValue(typ, st.Value.ValueString())
	// The API deletes the whole set of name and type. Values that someone else added to it would go with it, so name them. When the own value is not in the set any more (changed outside, or destroy without refresh), the set is somebody else's: nothing is deleted.
	if recs, e := r.listRecords(ctx, api, zone, k); e != nil {
		resp.Diagnostics.AddWarning("Weitere Werte nicht geprüft", "Ob der Satz außer diesem Wert weitere enthält, ließ sich nicht prüfen ("+e.summary+"); die API löscht alle Werte desselben Namens und Typs zugleich.")
	} else {
		var others []string
		own := false
		for _, rec := range sameSet(recs, normalizeName(st.Name.ValueString(), zone), typ) {
			if v := recordValueOf(rec, typ); v != want {
				others = append(others, v)
			} else {
				own = true
			}
		}
		if !own {
			detail := fmt.Sprintf("Den Wert %s gibt es für %s (%s) in %s nicht mehr; der Eintrag wird nur aus dem State entfernt, gelöscht wird nichts.", st.Value.ValueString(), st.Name.ValueString(), typ, zone)
			if len(others) > 0 {
				detail += fmt.Sprintf(" Die vorhandenen Werte (%s) bleiben bestehen.", strings.Join(others, ", "))
			}
			resp.Diagnostics.AddWarning("DNS-Eintrag nicht mehr vorhanden", detail)
			return
		}
		if len(others) > 0 {
			resp.Diagnostics.AddWarning("Weitere Werte desselben Namens werden mitgelöscht", fmt.Sprintf("Die DNS-API löscht alle Werte von %s (%s) in %s zugleich. Außer %s gibt es dort noch: %s. Lege sie bei Bedarf neu an.", st.Name.ValueString(), typ, zone, st.Value.ValueString(), strings.Join(others, ", ")))
		}
	}
	res, err := api.DeleteDnsRecordWithResponse(ctx, r.body(st, k))
	if err != nil {
		resp.Diagnostics.AddError("DNS-Eintrag konnte nicht gelöscht werden", err.Error())
		return
	}
	if res.StatusCode() != http.StatusOK && res.StatusCode() != http.StatusNoContent {
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
	}
}

func pathOf(attr string) path.Path { return path.Root(attr) }

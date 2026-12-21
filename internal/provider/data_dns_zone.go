package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSource              = (*dnsZoneDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*dnsZoneDataSource)(nil)
)

// NewDNSZoneDataSource creates the data source dhbwcloud_dns_zone: an existing zone of the caller (such as the personal zone), read with GET /v1/zones/{zone} and never changed or deleted, with its TSIG key and the nameserver for updates.
func NewDNSZoneDataSource() datasource.DataSource { return &dnsZoneDataSource{} }

type dnsZoneDataSource struct{ clients *Clients }

func (d *dnsZoneDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_zone"
}

func (d *dnsZoneDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An existing DNS zone of the caller, for example the personal zone <name>.users.dhbw.site, read without managing it: tofu destroy leaves it alone. Gives the TSIG key and the nameserver for RFC 2136 updates (name, IP address and port), so a configuration can write the settings of ddclient, certbot or acme.sh. The TSIG key ends up in the state (sensitive), so keep the state private.",
		Attributes: map[string]schema.Attribute{
			"name":                  schema.StringAttribute{Required: true, Validators: []validator.String{zoneNameValidator{}}, Description: "Name of the zone, lowercase and without a trailing dot."},
			"id":                    schema.StringAttribute{Computed: true, Description: "Name of the zone."},
			"tsig_key_name":         schema.StringAttribute{Computed: true, Description: "Name of the TSIG key used to write records of the zone; null with a read-only API token."},
			"tsig_algorithm":        schema.StringAttribute{Computed: true, Description: "Algorithm of the TSIG key, e.g. hmac-sha256; null with a read-only API token."},
			"tsig_key":              schema.StringAttribute{Computed: true, Sensitive: true, Description: "TSIG key of the zone; null with a read-only API token, because the API does not return it then."},
			"update_server":         schema.StringAttribute{Computed: true, Description: updateServerDescription},
			"update_server_address": schema.StringAttribute{Computed: true, Description: updateAddressDescription},
			"update_port":           schema.Int64Attribute{Computed: true, Description: updatePortDescription},
		},
	}
}

func (d *dnsZoneDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics); ok {
		d.clients = c
	}
}

func (d *dnsZoneDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m dnsZoneModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	api := dnsAPI(d.clients, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := m.Name.ValueString()
	res, err := api.GetZoneWithResponse(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("DNS zone could not be read", err.Error())
		return
	}
	switch {
	case res.StatusCode() == http.StatusNotFound:
		resp.Diagnostics.AddError("DNS zone not found", fmt.Sprintf("The zone %s does not exist. A personal zone exists once it has been activated in the self-service under DNS and certificates.", name))
		return
	case isNotOwner(res.StatusCode(), res.Body):
		resp.Diagnostics.AddError("Not an owner of the DNS zone", fmt.Sprintf("According to the DNS API, the zone %s is not yours.", name))
		return
	case res.StatusCode() != http.StatusOK:
		resp.Diagnostics.Append(APIError("DNS", res.StatusCode(), res.Body))
		return
	}
	m.ID = types.StringValue(strings.TrimSpace(name))
	if k := keyOf(zoneOfGet(res)); k.complete() {
		m.TSIGKeyName, m.TSIGAlgorithm, m.TSIGKey = types.StringValue(k.Name), types.StringValue(k.Algorithm), types.StringValue(k.Key)
	} else {
		m.TSIGKeyName, m.TSIGAlgorithm, m.TSIGKey = types.StringNull(), types.StringNull(), types.StringNull()
		resp.Diagnostics.AddWarning("No TSIG key", fmt.Sprintf("The DNS API returned the zone %s without its TSIG key, as it does for a read-only API token. Use a token with write access to get the key.", name))
	}
	u := updateServerValues(ctx, d.clients, &resp.Diagnostics)
	m.UpdateServer, m.UpdateAddress, m.UpdatePort = u.Server, u.Address, u.Port
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

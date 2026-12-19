package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/goccy/go-yaml"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	osmgt "github.com/pfisterer/openstack-management-api/client-go"
)

const (
	defaultCredentialTTLHours = 2
	defaultCredentialName     = "opentofu"
	privateCredentialID       = "credential_id"
)

var (
	_ ephemeral.EphemeralResource              = (*openStackCredentialsEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithConfigure = (*openStackCredentialsEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithClose     = (*openStackCredentialsEphemeral)(nil)
)

// NewOpenStackCredentialsEphemeral creates the ephemeral resource dhbwcloud_openstack_credentials: a short-lived application credential for one project that is created when a run opens it and deleted when the run ends, and never stored in state or plan.
func NewOpenStackCredentialsEphemeral() ephemeral.EphemeralResource {
	return &openStackCredentialsEphemeral{}
}

type openStackCredentialsEphemeral struct{ clients *Clients }

type openStackCredentialsModel struct {
	ProjectID                   types.String `tfsdk:"project_id"`
	TTLHours                    types.Int64  `tfsdk:"ttl_hours"`
	Name                        types.String `tfsdk:"name"`
	AuthURL                     types.String `tfsdk:"auth_url"`
	Region                      types.String `tfsdk:"region"`
	ApplicationCredentialID     types.String `tfsdk:"application_credential_id"`
	ApplicationCredentialSecret types.String `tfsdk:"application_credential_secret"`
	ExpiresAt                   types.String `tfsdk:"expires_at"`
}

func (e *openStackCredentialsEphemeral) Metadata(_ context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_openstack_credentials"
}

func (e *openStackCredentialsEphemeral) Schema(_ context.Context, _ ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Kurzlebige OpenStack-Zugangsdaten (Application Credential) für ein Projekt. Sie werden zu Beginn des Laufs erzeugt, am Ende gelöscht und landen weder in State noch in Plan. Verwendbar für die Provider-Konfiguration des openstack-Providers. Projekte und die Infrastruktur darin gehören in getrennte Stacks, denn die Zugangsdaten gibt es erst, wenn das Projekt aktiv ist.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "ID des Projekts (Knoten-ID im Self-Service), z. B. dhbwcloud_project.x.id."},
			"ttl_hours":  schema.Int64Attribute{Optional: true, Description: fmt.Sprintf("Laufzeit in Stunden, 1 bis 24. Standard %d. Das Löschen am Ende des Laufs ist der Normalfall; die Laufzeit ist die Absicherung, falls es scheitert.", defaultCredentialTTLHours), Validators: []validator.Int64{int64validator.Between(1, 24)}},
			"name":       schema.StringAttribute{Optional: true, Description: fmt.Sprintf("Name der Zugangsdaten. Standard %q. Der Server hängt ein eigenes Suffix an.", defaultCredentialName)},

			"auth_url":                      schema.StringAttribute{Computed: true, Description: "Keystone-URL für die Anmeldung."},
			"region":                        schema.StringAttribute{Computed: true, Description: "OpenStack-Region."},
			"application_credential_id":     schema.StringAttribute{Computed: true, Description: "ID der Application Credential."},
			"application_credential_secret": schema.StringAttribute{Computed: true, Sensitive: true, Description: "Geheimnis der Application Credential."},
			"expires_at":                    schema.StringAttribute{Computed: true, Description: "Ablaufzeitpunkt (RFC 3339)."},
		},
	}
}

func (e *openStackCredentialsEphemeral) Configure(_ context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*Clients)
	if !ok {
		resp.Diagnostics.AddError("Unerwartete Provider-Daten", fmt.Sprintf("Erwartet wurde *Clients, erhalten %T.", req.ProviderData))
		return
	}
	e.clients = c
}

// openStackConfig reads /v1/config once per provider instance and returns the credentials block, nil when the server does not offer OpenStack credentials. A failed read is not cached, so the next resource tries again.
func (c *Clients) openStackConfig(ctx context.Context) (*osmgt.WebserverOpenStackCredentialsInfo, diag.Diagnostic) {
	c.osCfgMu.Lock()
	defer c.osCfgMu.Unlock()
	if !c.osCfgDone {
		r, err := c.OSMgt.GetConfigWithResponse(ctx)
		if err != nil {
			return nil, diag.NewErrorDiagnostic("os-mgt nicht erreichbar", err.Error())
		}
		if r.JSON200 == nil {
			return nil, APIError("os-mgt", r.StatusCode(), r.Body)
		}
		c.osCfg, c.osCfgDone = r.JSON200, true
	}
	return c.osCfg.OpenstackCredentials, nil
}

func (e *openStackCredentialsEphemeral) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var m openStackCredentialsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if e.clients == nil {
		resp.Diagnostics.AddError("Provider nicht konfiguriert", "Der Provider dhbwcloud wurde nicht konfiguriert.")
		return
	}
	if e.clients.OSMgtErr != nil {
		resp.Diagnostics.AddError("os-mgt nicht konfiguriert", e.clients.OSMgtErr.Error())
		return
	}
	info, d := e.clients.openStackConfig(ctx)
	if d != nil {
		resp.Diagnostics.Append(d)
		return
	}
	if info == nil || info.AuthUrl == nil || *info.AuthUrl == "" {
		resp.Diagnostics.AddError("OpenStack-Zugangsdaten nicht aktiviert", "Auf dieser DHBW-Cloud-Instanz sind OpenStack-Zugangsdaten nicht aktiviert (os-mgt nennt keinen Zugangsdaten-Block unter /v1/config). Wende dich an die Administration der Instanz.")
		return
	}

	ttl := int(m.TTLHours.ValueInt64())
	if m.TTLHours.IsNull() || m.TTLHours.IsUnknown() {
		ttl = defaultCredentialTTLHours
	}
	name := m.Name.ValueString()
	if m.Name.IsNull() || m.Name.IsUnknown() || name == "" {
		name = defaultCredentialName
	}
	nodeIDs := []string{m.ProjectID.ValueString()}
	r, err := e.clients.OSMgt.CreateOpenStackCredentialsWithResponse(ctx, osmgt.CreateOpenStackCredentialsJSONRequestBody{NodeIds: &nodeIDs, Name: &name, ExpiresInHours: &ttl})
	if err != nil {
		resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
		return
	}
	if r.JSON201 == nil || r.JSON201.Credentials == nil || len(*r.JSON201.Credentials) != 1 || (*r.JSON201.Credentials)[0].Id == nil {
		if r.JSON201 != nil {
			resp.Diagnostics.AddError("Unerwartete Antwort von os-mgt", "Die Antwort enthält nicht genau eine Zugangsdaten-ID.")
			return
		}
		resp.Diagnostics.Append(APIError("os-mgt", r.StatusCode(), r.Body))
		return
	}
	cred := (*r.JSON201.Credentials)[0]
	id := *cred.Id
	// From here on the credential exists on the server; Close only runs after a successful Open, so a failure below deletes the credential right away.
	secret, err := secretFromCloudsYAML(deref(r.JSON201.CloudsYaml), id)
	if err != nil {
		e.deleteBestEffort(ctx, id)
		resp.Diagnostics.AddError("Unerwartete Antwort von os-mgt", err.Error())
		return
	}

	m.AuthURL = types.StringValue(*info.AuthUrl)
	m.Region = types.StringValue(deref(info.Region))
	m.ApplicationCredentialID = types.StringValue(id)
	m.ApplicationCredentialSecret = types.StringValue(secret)
	m.ExpiresAt = types.StringValue(deref(cred.ExpiresAt))
	resp.Diagnostics.Append(resp.Result.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		e.deleteBestEffort(ctx, id)
		return
	}
	idJSON, _ := json.Marshal(id)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateCredentialID, idJSON)...)
}

// Close deletes the credential Open created. It never fails the run: the credential expires on its own, so a failed deletion is only a warning.
func (e *openStackCredentialsEphemeral) Close(ctx context.Context, req ephemeral.CloseRequest, resp *ephemeral.CloseResponse) {
	raw, d := req.Private.GetKey(ctx, privateCredentialID)
	resp.Diagnostics.Append(d...)
	var id string
	if len(raw) == 0 || json.Unmarshal(raw, &id) != nil || id == "" {
		resp.Diagnostics.AddWarning("OpenStack-Zugangsdaten nicht gelöscht", "Die ID der Zugangsdaten ist nicht bekannt, deshalb wurden sie nicht gelöscht. Sie laufen von selbst ab.")
		return
	}
	if err := e.delete(ctx, id); err != nil {
		resp.Diagnostics.AddWarning("OpenStack-Zugangsdaten nicht gelöscht", fmt.Sprintf("Die Zugangsdaten %s konnten nicht gelöscht werden und laufen deshalb erst zum Ablaufzeitpunkt ab: %s", id, err))
	}
}

func (e *openStackCredentialsEphemeral) delete(ctx context.Context, id string) error {
	if e.clients == nil || e.clients.OSMgt == nil {
		return fmt.Errorf("os-mgt ist nicht konfiguriert")
	}
	r, err := e.clients.OSMgt.DeleteOpenStackCredentialWithResponse(ctx, id)
	if err != nil {
		return err
	}
	if s := r.StatusCode(); s < 200 || s >= 300 {
		dg := APIError("os-mgt", s, r.Body)
		return fmt.Errorf("%s: %s", dg.Summary(), dg.Detail())
	}
	return nil
}

func (e *openStackCredentialsEphemeral) deleteBestEffort(ctx context.Context, id string) {
	_ = e.delete(ctx, id)
}

// secretFromCloudsYAML takes the secret of credential id out of the clouds.yaml the server returns: the credential list itself never carries secrets.
func secretFromCloudsYAML(doc, id string) (string, error) {
	var f struct {
		Clouds map[string]struct {
			Auth struct {
				ID     string `yaml:"application_credential_id"`
				Secret string `yaml:"application_credential_secret"`
			} `yaml:"auth"`
		} `yaml:"clouds"`
	}
	if err := yaml.Unmarshal([]byte(doc), &f); err != nil {
		return "", fmt.Errorf("clouds.yaml nicht lesbar: %w", err)
	}
	for _, c := range f.Clouds {
		if c.Auth.ID == id && c.Auth.Secret != "" {
			return c.Auth.Secret, nil
		}
	}
	return "", fmt.Errorf("clouds.yaml enthält kein Geheimnis zur Zugangsdaten-ID %s", id)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

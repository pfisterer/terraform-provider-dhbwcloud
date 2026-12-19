package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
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
		Description: "Short-lived OpenStack credentials (application credential) for a project. They are created at the start of the run and deleted at the end (after a failed run only during the next run, see ttl_hours), do not end up in state or plan, and do not appear in the project history. The DHBW Cloud instance must offer OpenStack credentials; its administration enables this. Usable for the provider configuration of the openstack provider. Projects and the infrastructure in them belong in separate stacks, because the credentials only exist once the project is active.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "ID of the project (node ID in the self-service), e.g. dhbwcloud_project.x.id."},
			"ttl_hours":  schema.Int64Attribute{Optional: true, Description: fmt.Sprintf("Lifetime in hours, 1 to 24. Default %d. Deleting at the end of the run is the normal case; the lifetime is the safeguard in case that fails. If the run fails (for example a failed apply), OpenTofu does not call the delete: the credentials then stay valid until they expire and are deleted during the next run with the same name once they have expired. A short lifetime keeps this window small.", defaultCredentialTTLHours), Validators: []validator.Int64{int64validator.Between(1, 24)}},
			"name":       schema.StringAttribute{Optional: true, Description: fmt.Sprintf("Name of the credentials. Default %q. The server appends a suffix of its own, \" #...\". When opened, the resource deletes expired credentials of its own whose name begins this way (leftovers of failed runs); credentials that are still valid are left untouched.", defaultCredentialName)},

			"auth_url":                      schema.StringAttribute{Computed: true, Description: "Keystone URL for authentication."},
			"region":                        schema.StringAttribute{Computed: true, Description: "OpenStack region."},
			"application_credential_id":     schema.StringAttribute{Computed: true, Description: "ID of the application credential."},
			"application_credential_secret": schema.StringAttribute{Computed: true, Sensitive: true, Description: "Secret of the application credential."},
			"expires_at":                    schema.StringAttribute{Computed: true, Description: "Expiry time (RFC 3339)."},
		},
	}
}

func (e *openStackCredentialsEphemeral) Configure(_ context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*Clients)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Expected *Clients, got %T.", req.ProviderData))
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
			return nil, diag.NewErrorDiagnostic("os-mgt not reachable", err.Error())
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
		resp.Diagnostics.AddError("Provider not configured", "The dhbwcloud provider has not been configured.")
		return
	}
	if e.clients.OSMgtErr != nil {
		resp.Diagnostics.AddError("os-mgt not configured", e.clients.OSMgtErr.Error())
		return
	}
	info, d := e.clients.openStackConfig(ctx)
	if d != nil {
		resp.Diagnostics.Append(d)
		return
	}
	if info == nil || info.AuthUrl == nil || *info.AuthUrl == "" {
		resp.Diagnostics.AddError("OpenStack credentials not enabled", "OpenStack credentials are not enabled on this DHBW Cloud instance (os-mgt reports no credentials block under /v1/config). Contact the administration of the instance.")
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
	if info.MaxTtlHours != nil && *info.MaxTtlHours > 0 && ttl > *info.MaxTtlHours {
		resp.Diagnostics.AddAttributeError(path.Root("ttl_hours"), "Lifetime too long", fmt.Sprintf("This DHBW Cloud instance allows a lifetime of at most %d hours, %d requested.", *info.MaxTtlHours, ttl))
		return
	}
	nodeIDs := []string{m.ProjectID.ValueString()}
	r, err := e.clients.OSMgt.CreateOpenStackCredentialsWithResponse(ctx, osmgt.CreateOpenStackCredentialsJSONRequestBody{NodeIds: &nodeIDs, Name: &name, ExpiresInHours: &ttl, Ephemeral: new(true)})
	if err != nil {
		resp.Diagnostics.AddError("os-mgt not reachable", err.Error())
		return
	}
	if r.JSON201 == nil {
		resp.Diagnostics.Append(APIError("os-mgt", r.StatusCode(), r.Body))
		return
	}
	// From here on credentials exist on the server; Close only runs after a successful Open, so every failure below deletes them right away.
	var ids []string
	if r.JSON201.Credentials != nil {
		for _, c := range *r.JSON201.Credentials {
			if c.Id != nil {
				ids = append(ids, *c.Id)
			}
		}
	}
	fail := func(d diag.Diagnostic) {
		resp.Diagnostics.Append(d)
		for _, id := range ids {
			if err := e.delete(ctx, id); err != nil {
				resp.Diagnostics.AddWarning("OpenStack credentials not deleted", fmt.Sprintf("The credentials %s could not be deleted again and only expire at their expiry time: %s", id, err))
			}
		}
	}
	if len(ids) != 1 || len(*r.JSON201.Credentials) != 1 {
		fail(diag.NewErrorDiagnostic("Unexpected response from os-mgt", "The response does not contain exactly one credentials ID."))
		return
	}
	cred := (*r.JSON201.Credentials)[0]
	id := ids[0]
	secret, err := secretFromCloudsYAML(deref(r.JSON201.CloudsYaml), id)
	if err != nil {
		fail(diag.NewErrorDiagnostic("Unexpected response from os-mgt", err.Error()))
		return
	}

	m.AuthURL = types.StringValue(*info.AuthUrl)
	m.Region = types.StringValue(deref(info.Region))
	m.ApplicationCredentialID = types.StringValue(id)
	m.ApplicationCredentialSecret = types.StringValue(secret)
	m.ExpiresAt = types.StringValue(deref(cred.ExpiresAt))
	idJSON, _ := json.Marshal(id)
	if d := resp.Private.SetKey(ctx, privateCredentialID, idJSON); d.HasError() {
		fail(d.Errors()[0])
		return
	}
	if d := resp.Result.Set(ctx, &m); d.HasError() {
		fail(d.Errors()[0])
		return
	}
	resp.Diagnostics.Append(e.pruneExpired(ctx, name, id, time.Now())...)
}

// pruneExpired deletes the caller's credentials that this resource created in earlier runs and that have expired. OpenTofu does not call Close after a failed apply, so such a run leaves its credential behind: valid until it expires, and listed in Keystone and the portal after that. Only credentials whose name is name plus the server's suffix " #..." and whose expiry lies in the past go, so the credential of a run in parallel is never touched; keep (the one just created) is skipped anyway. Nothing here fails the run: every problem is a warning.
func (e *openStackCredentialsEphemeral) pruneExpired(ctx context.Context, name, keep string, now time.Time) diag.Diagnostics {
	var diags diag.Diagnostics
	r, err := e.clients.OSMgt.ListOpenStackCredentialsWithResponse(ctx)
	if err == nil && r.JSON200 == nil {
		dg := APIError("os-mgt", r.StatusCode(), r.Body)
		err = fmt.Errorf("%s: %s", dg.Summary(), dg.Detail())
	}
	if err != nil {
		diags.AddWarning("Expired OpenStack credentials not cleaned up", fmt.Sprintf("The list of your own credentials could not be read, so expired credentials from earlier runs were not deleted: %s", err))
		return diags
	}
	var failed []string
	for _, c := range *r.JSON200 {
		id := deref(c.Id)
		if id == "" || id == keep || !strings.HasPrefix(deref(c.Name), name+" #") || c.ExpiresAt == nil {
			continue
		}
		exp, err := time.Parse(time.RFC3339, *c.ExpiresAt)
		if err != nil || !exp.Before(now) {
			continue
		}
		if err := e.delete(ctx, id); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s)", id, err))
		}
	}
	if len(failed) > 0 {
		diags.AddWarning("Expired OpenStack credentials not deleted", "Expired credentials from earlier runs could not be deleted; the next run will try again: "+strings.Join(failed, "; "))
	}
	return diags
}

// Close deletes the credential Open created. It never fails the run: the credential expires on its own, so a failed deletion is only a warning.
func (e *openStackCredentialsEphemeral) Close(ctx context.Context, req ephemeral.CloseRequest, resp *ephemeral.CloseResponse) {
	raw, d := req.Private.GetKey(ctx, privateCredentialID)
	var id string
	if d.HasError() || len(raw) == 0 || json.Unmarshal(raw, &id) != nil || id == "" {
		resp.Diagnostics.AddWarning("OpenStack credentials not deleted", "The ID of the credentials is not known, so they were not deleted. They expire on their own.")
		return
	}
	if err := e.delete(ctx, id); err != nil {
		resp.Diagnostics.AddWarning("OpenStack credentials not deleted", fmt.Sprintf("The credentials %s could not be deleted and therefore only expire at their expiry time: %s", id, err))
	}
}

func (e *openStackCredentialsEphemeral) delete(ctx context.Context, id string) error {
	if e.clients == nil || e.clients.OSMgt == nil {
		return fmt.Errorf("os-mgt is not configured")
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

// errCloudsYAML is all that is ever said about a clouds.yaml that cannot be used: nothing of its content may reach a diagnostic.
var errCloudsYAML = errors.New("The response from os-mgt does not contain a readable secret for the new application credential. It was deleted again; try again.")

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
	// The parser's error quotes the source lines around the failing token, which can be the secret, so it is dropped here and never reaches a diagnostic or log.
	if yaml.Unmarshal([]byte(doc), &f) != nil {
		return "", errCloudsYAML
	}
	for _, c := range f.Clouds {
		if c.Auth.ID == id && c.Auth.Secret != "" {
			return c.Auth.Secret, nil
		}
	}
	return "", errCloudsYAML
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

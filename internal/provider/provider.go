package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	dynz "github.com/pfisterer/dynamic-zones/client-go"
	osmgt "github.com/pfisterer/openstack-management-api/client-go"
)

// Clients is the ProviderData handed to resources, data sources and ephemeral resources. A service without a token has no client; its error says where to put one and is reported by the first resource that needs the service, not when the provider is configured.
type Clients struct {
	OSMgt    *osmgt.ClientWithResponses
	DNS      *dynz.ClientWithResponses
	OSMgtErr error
	DNSErr   error

	// osCfg caches /v1/config of the os-mgt API: it is read at most once per provider instance, guarded for ephemeral resources that open in parallel.
	osCfgMu   sync.Mutex
	osCfgDone bool
	osCfg     *osmgt.WebserverConfigResponse

	// dnsURL is the base address of the DNS API; dnsServer caches what its /config.json says about the nameserver for RFC 2136 updates, read at most once per provider instance.
	dnsURL        string
	dnsServerMu   sync.Mutex
	dnsServerDone bool
	dnsServer     updateServer
	dnsServerErr  error
}

// httpTimeout bounds every API call, so a hanging API ends the run with an error instead of hanging it until Ctrl-C.
const httpTimeout = 60 * time.Second

// NewClients builds the API clients of cfg; each authenticates with Authorization: Bearer and gives up on a call after httpTimeout. The message for a missing token names the credentials file that was actually looked at.
func NewClients(cfg ResolvedConfig) *Clients {
	c := &Clients{dnsURL: cfg.DNSURL}
	file := cfg.CredentialsFile
	if file == "" {
		file = defaultCredentials
	}
	if cfg.OSMgtToken == "" {
		c.OSMgtErr = fmt.Errorf("No API token is configured for os-mgt. Set the attribute os_mgt_token or the environment variable DHBW_CLOUD_OS_MGT_TOKEN, or add the token under os_mgt in the credentials file %s.", file)
	} else if cl, err := osmgt.NewClientWithResponses(cfg.OSMgtURL, osmgt.WithHTTPClient(&http.Client{Timeout: httpTimeout}), osmgt.WithRequestEditorFn(bearer(cfg.OSMgtToken))); err != nil {
		c.OSMgtErr = err
	} else {
		c.OSMgt = cl
	}
	if cfg.DNSToken == "" {
		c.DNSErr = fmt.Errorf("No API token is configured for DNS. Set the attribute dns_token or the environment variable DHBW_CLOUD_DNS_TOKEN, or add the token under dns in the credentials file %s.", file)
	} else if cl, err := dynz.NewClientWithResponses(cfg.DNSURL, dynz.WithHTTPClient(&http.Client{Timeout: httpTimeout}), dynz.WithRequestEditorFn(bearer(cfg.DNSToken))); err != nil {
		c.DNSErr = err
	} else {
		c.DNS = cl
	}
	return c
}

// bearer authenticates a request with an API token; the client packages declare identical editor types, so one function serves both.
func bearer(token string) func(context.Context, *http.Request) error {
	return func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
}

type dhbwCloudProvider struct{ version string }

var (
	_ provider.Provider                       = (*dhbwCloudProvider)(nil)
	_ provider.ProviderWithEphemeralResources = (*dhbwCloudProvider)(nil)
)

// New returns the provider factory for providerserver.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &dhbwCloudProvider{version: version} }
}

func (p *dhbwCloudProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "dhbwcloud"
	resp.Version = p.version
}

func (p *dhbwCloudProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Provider for the DHBW Cloud self-service: OpenStack credentials, projects and DNS.",
		Attributes: map[string]schema.Attribute{
			"os_mgt_url":   schema.StringAttribute{Optional: true, Description: "URL of the os-mgt API. Default https://os-mgt-api.apps.dhbw.cloud, environment variable DHBW_CLOUD_OS_MGT_URL."},
			"os_mgt_token": schema.StringAttribute{Optional: true, Sensitive: true, Description: "API token of the os-mgt API. Environment variable DHBW_CLOUD_OS_MGT_TOKEN or credentials file."},
			"dns_url":      schema.StringAttribute{Optional: true, Description: "URL of the DNS API. Default https://dyndnsapi.dhbw.cloud, environment variable DHBW_CLOUD_DNS_URL."},
			"dns_token":    schema.StringAttribute{Optional: true, Sensitive: true, Description: "API token of the DNS API. Environment variable DHBW_CLOUD_DNS_TOKEN or credentials file."},
		},
	}
}

func (p *dhbwCloudProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var model ProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cfg, err := LoadConfig(model, os.Getenv, os.ReadFile)
	if err != nil {
		resp.Diagnostics.AddError("Credentials could not be loaded", err.Error())
		return
	}
	clients := NewClients(cfg)
	resp.ResourceData = clients
	resp.DataSourceData = clients
	resp.EphemeralResourceData = clients
}

func (p *dhbwCloudProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewProjectResource, NewDNSZoneResource, NewDNSRecordResource}
}

func (p *dhbwCloudProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewProjectDataSource, NewProjectsDataSource, NewDNSZoneDataSource}
}

func (p *dhbwCloudProvider) EphemeralResources(context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{NewOpenStackCredentialsEphemeral}
}

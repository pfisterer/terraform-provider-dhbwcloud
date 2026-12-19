package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	osmgt "github.com/pfisterer/openstack-management-api/client-go"
)

var (
	_ datasource.DataSource              = (*projectDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*projectDataSource)(nil)
)

// NewProjectDataSource creates the data source dhbwcloud_project: one project of the caller, found by node id or by name among the projects /v1/nodes/mine lists.
func NewProjectDataSource() datasource.DataSource { return &projectDataSource{} }

type projectDataSource struct{ clients *Clients }

// projectModel is the shape of one project in both data sources. Node field mapping: id = Node.id, name = Node.name, status = Node.status, keystone_project_id = Node.bindings["openstack"].external_id (empty string while the project is not set up), owner = Node.owner, budget_ids = Node.funding_budget_ids, termination_date = Node.termination_date, limits = Node.limit (resource id to number).
type projectModel struct {
	ID              types.String `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	Status          types.String `tfsdk:"status"`
	KeystoneProject types.String `tfsdk:"keystone_project_id"`
	Owner           types.String `tfsdk:"owner"`
	BudgetIDs       types.List   `tfsdk:"budget_ids"`
	TerminationDate types.String `tfsdk:"termination_date"`
	Limits          types.Map    `tfsdk:"limits"`
}

// projectAttrTypes is the object type of projectModel, used for the nested list of dhbwcloud_projects.
var projectAttrTypes = map[string]attr.Type{
	"id": types.StringType, "name": types.StringType, "status": types.StringType, "keystone_project_id": types.StringType,
	"owner": types.StringType, "budget_ids": types.ListType{ElemType: types.StringType}, "termination_date": types.StringType,
	"limits": types.MapType{ElemType: types.Int64Type},
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Ein Projekt aus dem Self-Service, gefunden über die ID oder den Namen unter den Projekten, die der API-Token sieht. Genau eines von id und name ist anzugeben.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Optional: true, Computed: true, Description: "Knoten-ID des Projekts im Self-Service.",
				Validators: []validator.String{stringvalidator.ExactlyOneOf(path.MatchRoot("name"))}},
			"name":                schema.StringAttribute{Optional: true, Computed: true, Description: "Name des Projekts; muss unter den sichtbaren Projekten eindeutig sein."},
			"status":              schema.StringAttribute{Computed: true, Description: "Status im Self-Service, z. B. pending, approved, change_pending, released."},
			"keystone_project_id": schema.StringAttribute{Computed: true, Description: "ID des OpenStack-Projekts; leer, solange das Projekt noch nicht eingerichtet ist."},
			"owner":               schema.StringAttribute{Computed: true, Description: "Eigentümer des Projekts."},
			"budget_ids":          schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "IDs der Budgets, die das Projekt finanzieren."},
			"termination_date":    schema.StringAttribute{Computed: true, Description: "Enddatum des Projekts."},
			"limits":              schema.MapAttribute{Computed: true, ElementType: types.Int64Type, Description: "Zugeteilte Ressourcen (Ressource zu Menge), z. B. cores, ram (GB) und storage (GB); die Schlüssel sind die IDs der Ressourcen im Portal."},
		},
	}
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics)
	if ok {
		d.clients = c
	}
}

// dataSourceClients type-asserts the provider data; nil provider data (validation before Configure) is not an error.
func dataSourceClients(data any, diags *diag.Diagnostics) (*Clients, bool) {
	if data == nil {
		return nil, false
	}
	c, ok := data.(*Clients)
	if !ok {
		diags.AddError("Unerwartete Provider-Daten", fmt.Sprintf("Erwartet wurde *Clients, erhalten %T.", data))
		return nil, false
	}
	return c, true
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg projectModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.clients.OSMgt == nil {
		resp.Diagnostics.AddError("os-mgt nicht konfiguriert", d.clients.OSMgtErr.Error())
		return
	}
	var node osmgt.ModelNode
	if !cfg.ID.IsNull() && !cfg.ID.IsUnknown() {
		r, err := d.clients.OSMgt.GetNodeWithResponse(ctx, cfg.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("os-mgt nicht erreichbar", err.Error())
			return
		}
		if r.JSON200 == nil {
			resp.Diagnostics.Append(APIError("os-mgt", r.StatusCode(), r.Body))
			return
		}
		node = *r.JSON200
		if node.Kind == nil || *node.Kind != osmgt.ModelNodeKindProject {
			resp.Diagnostics.AddError("Kein Projekt", fmt.Sprintf("Der Knoten %q ist kein Projekt.", cfg.ID.ValueString()))
			return
		}
	} else {
		projects, dg := listMyProjects(ctx, d.clients.OSMgt)
		resp.Diagnostics.Append(dg...)
		if resp.Diagnostics.HasError() {
			return
		}
		name := cfg.Name.ValueString()
		var ids []string
		var match osmgt.ModelNode
		for _, p := range projects {
			if p.Name != nil && *p.Name == name {
				ids = append(ids, deref(p.Id))
				match = p
			}
		}
		switch len(ids) {
		case 0:
			resp.Diagnostics.AddError("Projekt nicht gefunden", fmt.Sprintf("Unter den Projekten, die dieser API-Token sieht, gibt es keines mit dem Namen %q.", name))
			return
		case 1:
			node = match
		default:
			resp.Diagnostics.AddError("Projektname nicht eindeutig", fmt.Sprintf("Der Name %q passt auf mehrere Projekte (%s). Verwende stattdessen das Attribut id.", name, strings.Join(ids, ", ")))
			return
		}
	}
	m, dg := nodeToProject(node)
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func strOrNull(s *string) types.String {
	if s == nil {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

// nodeToProject maps an API node to projectModel (see the field mapping there). Absent optional fields become null, except keystone_project_id, which is "" until the OpenStack binding reports the project.
func nodeToProject(n osmgt.ModelNode) (projectModel, diag.Diagnostics) {
	var diags, dg diag.Diagnostics
	m := projectModel{ID: strOrNull(n.Id), Name: strOrNull(n.Name), Status: strOrNull(n.Status), Owner: strOrNull(n.Owner), TerminationDate: strOrNull(n.TerminationDate)}
	m.KeystoneProject = types.StringValue("")
	if n.Bindings != nil {
		if b, ok := (*n.Bindings)["openstack"]; ok {
			m.KeystoneProject = types.StringValue(deref(b.ExternalId))
		}
	}
	budgets := []string{}
	if n.FundingBudgetIds != nil {
		budgets = *n.FundingBudgetIds
	}
	m.BudgetIDs, dg = types.ListValueFrom(context.Background(), types.StringType, budgets)
	diags.Append(dg...)
	limits := map[string]int64{}
	if n.Limit != nil {
		for k, v := range *n.Limit {
			limits[k] = int64(v)
		}
	}
	m.Limits, dg = types.MapValueFrom(context.Background(), types.Int64Type, limits)
	diags.Append(dg...)
	return m, diags
}

// listMyProjects reads every page of /v1/nodes/mine and keeps the nodes of kind project.
func listMyProjects(ctx context.Context, c *osmgt.ClientWithResponses) ([]osmgt.ModelNode, diag.Diagnostics) {
	const pageSize = 100
	var out []osmgt.ModelNode
	for offset := 0; ; {
		limit, off := pageSize, offset
		r, err := c.ListMyNodesWithResponse(ctx, &osmgt.ListMyNodesParams{Limit: &limit, Offset: &off})
		if err != nil {
			return nil, diag.Diagnostics{diag.NewErrorDiagnostic("os-mgt nicht erreichbar", err.Error())}
		}
		if r.JSON200 == nil {
			return nil, diag.Diagnostics{APIError("os-mgt", r.StatusCode(), r.Body)}
		}
		items := []osmgt.ModelNode{}
		if r.JSON200.Items != nil {
			items = *r.JSON200.Items
		}
		for _, n := range items {
			if n.Kind == nil || *n.Kind == osmgt.ModelNodeKindProject {
				out = append(out, n)
			}
		}
		offset += len(items)
		if len(items) == 0 || r.JSON200.Total == nil || offset >= *r.JSON200.Total {
			return out, nil
		}
	}
}

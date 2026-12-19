package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSource              = (*projectsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*projectsDataSource)(nil)
)

// NewProjectsDataSource creates the data source dhbwcloud_projects: all projects the API token sees, from /v1/nodes/mine, in the shape of dhbwcloud_project.
func NewProjectsDataSource() datasource.DataSource { return &projectsDataSource{} }

type projectsDataSource struct{ clients *Clients }

type projectsModel struct {
	Projects types.List `tfsdk:"projects"`
}

func (d *projectsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_projects"
}

func (d *projectsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "All projects the API token can see in the self-service (projects only, no budgets).",
		Attributes: map[string]schema.Attribute{
			"projects": schema.ListNestedAttribute{
				Computed:    true,
				Description: "The projects, each with the same attributes as dhbwcloud_project.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":                  schema.StringAttribute{Computed: true, Description: "Node ID of the project."},
					"name":                schema.StringAttribute{Computed: true, Description: "Name of the project."},
					"status":              schema.StringAttribute{Computed: true, Description: "Status in the self-service."},
					"keystone_project_id": schema.StringAttribute{Computed: true, Description: "ID of the OpenStack project; empty until the project has been set up."},
					"owner":               schema.StringAttribute{Computed: true, Description: "Owner of the project."},
					"budget_ids":          schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "IDs of the funding budgets."},
					"termination_date":    schema.StringAttribute{Computed: true, Description: "End date of the project."},
					"limits":              schema.MapAttribute{Computed: true, ElementType: types.Int64Type, Description: "Allocated resources (resource to amount)."},
				}},
			},
		},
	}
}

func (d *projectsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c, ok := dataSourceClients(req.ProviderData, &resp.Diagnostics); ok {
		d.clients = c
	}
}

func (d *projectsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.clients.OSMgt == nil {
		resp.Diagnostics.AddError("os-mgt not configured", d.clients.OSMgtErr.Error())
		return
	}
	nodes, dg := listMyProjects(ctx, d.clients.OSMgt)
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() {
		return
	}
	models := make([]projectModel, 0, len(nodes))
	for _, n := range nodes {
		m, dg := nodeToProject(n)
		resp.Diagnostics.Append(dg...)
		models = append(models, m)
	}
	list, dg := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: projectAttrTypes}, models)
	resp.Diagnostics.Append(dg...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &projectsModel{Projects: list})...)
}

# All projects the API token can see, with the same attributes as dhbwcloud_project.
data "dhbwcloud_projects" "all" {}

output "active_project_names" {
  value = [for p in data.dhbwcloud_projects.all.projects : p.name if p.status == "approved"]
}

# Alle Projekte, die das API-Token sieht, mit denselben Attributen wie dhbwcloud_project.
data "dhbwcloud_projects" "all" {}

output "active_project_names" {
  value = [for p in data.dhbwcloud_projects.all.projects : p.name if p.status == "approved"]
}

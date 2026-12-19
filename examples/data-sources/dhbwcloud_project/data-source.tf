# Looks up a project by name (among the projects the API token can see) or by ID; exactly one of the two. keystone_project_id is empty until the project has been set up in OpenStack.
data "dhbwcloud_project" "lab" {
  name = "Cloud Computing Lab Course"
}

output "openstack_project_id" {
  value = data.dhbwcloud_project.lab.keystone_project_id
}

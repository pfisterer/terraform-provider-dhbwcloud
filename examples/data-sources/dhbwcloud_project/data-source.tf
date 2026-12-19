# A project is found by name (among the projects the API token sees) or by id; exactly one of the two. keystone_project_id is empty until the project is set up in OpenStack.
data "dhbwcloud_project" "lab" {
  name = "Praktikum Cloud Computing"
}

output "openstack_project_id" {
  value = data.dhbwcloud_project.lab.keystone_project_id
}

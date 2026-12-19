# Sucht ein Projekt über den Namen (unter den Projekten, die das API-Token sieht) oder über die ID; genau eins von beiden. keystone_project_id ist leer, bis das Projekt in OpenStack eingerichtet ist.
data "dhbwcloud_project" "lab" {
  name = "Praktikum Cloud Computing"
}

output "openstack_project_id" {
  value = data.dhbwcloud_project.lab.keystone_project_id
}
